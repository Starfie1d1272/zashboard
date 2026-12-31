package recorder

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLegacyGlobalLatestAcrossCursorAndFrame(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "revision"}
	g := &history{id: b.ID}
	base := time.Now().UTC().Add(-time.Hour)
	t0 := timestamp(base)
	t1 := timestamp(base.Add(time.Minute))
	t2 := timestamp(base.Add(2 * time.Minute))
	old := g.event("health", t0, t0, "series", Data{"node": "a", "delayMs": 1, "success": true})
	later := old
	later.Observed = t2
	other := g.event("health", t1, t1, "other", Data{"node": "b", "delayMs": 2, "success": true})
	legacy := filepath.Join(dir, b.ID+".jsonl")
	var raw bytes.Buffer
	for _, v := range []row{old, other, later} {
		raw.Write(encoded(v))
		raw.WriteByte('\n')
	}
	if e := os.WriteFile(legacy, raw.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	cursor := ""
	seen := map[string]bool{}
	for {
		p, e := h.page("", "", "health", cursor, 1, nil)
		if e != nil {
			t.Fatal(e)
		}
		for _, v := range p["events"].([]Event) {
			if seen[v.ID] {
				t.Fatal("duplicate after cursor", v.ID)
			}
			seen[v.ID] = true
		}
		cursor = p["nextCursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(seen) != 2 {
		t.Fatal("latest view lost unique event", len(seen))
	}
	// The earlier version must not be resurrected by a query's time limit.
	p, e := h.page("", t1, "health", "", 10, nil)
	if e != nil || len(p["events"].([]Event)) != 1 || p["events"].([]Event)[0].ID != other.ID {
		t.Fatal("stale revision resurrected", e, p)
	}
	// A later physically separate frame is also globally canonical.
	f, e := os.OpenFile(h.path, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	newest := old
	newest.Observed = timestamp(base.Add(3 * time.Minute))
	if _, e = appendRawBatch(f, []row{newest}); e != nil {
		t.Fatal(e)
	}
	f.Close()
	h, e = openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	p, e = h.page("", "", "health", "", 1, nil)
	if e != nil || p["events"].([]Event)[0].Observed != newest.Observed {
		t.Fatal("cross-frame latest missing", e, p)
	}
	p, e = h.page("", "", "health", p["nextCursor"].(string), 1, nil)
	if e != nil || len(p["events"].([]Event)) != 1 || p["events"].([]Event)[0].ID != other.ID || p["nextCursor"] != "" {
		t.Fatal("cross-frame duplicate/page", e, p)
	}
}

func TestBadCompleteFrameHeaderDoesNotBecomeTornTail(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "bad-header"}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	ts := now()
	v := h.event("health", ts, ts, "series", Data{"node": "a", "delayMs": 1, "success": true})
	if e = h.commit([]row{v}, ts); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(h.path)
	if e != nil {
		t.Fatal(e)
	}
	off := int(h.frames[len(h.frames)-1].offset)
	n := binary.BigEndian.Uint32(raw[off : off+4])
	binary.BigEndian.PutUint32(raw[off:off+4], n+1) // Previously a complete frame was discarded as torn.
	if e = os.WriteFile(h.path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = openHistory(dir, b, 1<<20); e == nil {
		t.Fatal("bad header accepted")
	}
	after, _ := os.ReadFile(h.path)
	if !bytes.Equal(raw, after) {
		t.Fatal("original changed on invalid header")
	}
}

func TestSegmentChronologicalActualRouteAndRuleBoundary(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "chron"}, 65536)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-time.Hour)
	at := func(seconds int) string { return timestamp(base.Add(time.Duration(seconds) * time.Second)) }
	connection := func(id, leaf, rule string, when int, down uint64) row {
		ts := at(when)
		return h.event("connection", ts, ts, "conn:"+id, Data{"connectionId": id, "start": at(0), "chains": []string{leaf, "AI"}, "providerChains": []string{"airport", ""}, "rule": rule, "download": down, "upload": uint64(0)})
	}
	coverage := func(when int, state string) row {
		ts := at(when)
		return h.event("coverage", ts, ts, "coverage:connections", Data{"stream": "connections", "state": state})
	}
	// Simulate a late observation in a physically newer segment. The
	// aggregate must process it before the earlier-written route B.
	if e = h.commit([]row{coverage(29, "ok"), connection("real", "B", "r", 30, 1000)}, at(30)); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	if e = h.commit([]row{coverage(-1, "ok"), connection("real", "A", "r", 1, 100)}, at(31)); e != nil {
		t.Fatal(e)
	}
	if len(h.segments) != 1 {
		t.Fatal("expected sealed route B and active late A")
	}
	res := h.aggregate(at(0), at(40), map[string]string{"group": "AI"})
	for _, bucket := range res["routes"].([]*routeBucket) {
		if bucket.Node == "B" && (bucket.FirstDownload != 0 || bucket.DeltaDownload != 0) {
			t.Fatal("cross-route cumulative attributed to B", bucket)
		}
	}
	if res["changedRouteIntervalsExcluded"] != 1 {
		t.Fatal("missing chronological route boundary", res)
	}
	// Same path, different matching rule: later filtered row cannot claim the
	// counter difference accumulated before the filter boundary.
	if e = h.commit([]row{connection("rule", "same", "A", 40, 100), connection("rule", "same", "B", 41, 500)}, at(41)); e != nil {
		t.Fatal(e)
	}
	res = h.aggregate(at(35), at(45), map[string]string{"rule": "B"})
	buckets := res["routes"].([]*routeBucket)
	if len(buckets) != 1 || buckets[0].DeltaDownload != 0 || buckets[0].FirstDownload != 0 || res["filterOrWindowBoundariesExcluded"] != 1 {
		t.Fatal("filter boundary incorrectly attributed", res)
	}
}

func TestCoverageGapAndRawCounterResetAreNotAttributed(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "gaps"}, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-20 * time.Hour)
	at := func(s int) string { return timestamp(base.Add(time.Duration(s) * time.Second)) }
	point := func(s int, down uint64) row {
		ts := at(s)
		return h.event("connection", ts, ts, "conn:a", Data{"connectionId": "a", "start": at(0), "chains": []string{"JP", "AI"}, "download": down, "upload": uint64(0)})
	}
	cov := func(s int, status string) row {
		ts := at(s)
		return h.event("coverage", ts, ts, "coverage:connections", Data{"stream": "connections", "state": status})
	}
	if e = h.commit([]row{cov(-1, "ok"), point(1, 100), cov(10, "error"), cov(20, "ok"), point(30, 200), point(60, 250), point(3600, 500)}, at(3600)); e != nil {
		t.Fatal(e)
	}
	r := h.aggregate(at(0), at(3601), nil)
	b := r["routes"].([]*routeBucket)
	if len(b) != 1 || b[0].DeltaDownload != 50 || r["coverageOrGapIntervalsExcluded"] != 2 {
		t.Fatal("missing connection coverage/gap barrier", r)
	}
	// Actual Controller polling, not constructed aggregate rows: hidden reset
	// 150 -> 110 must survive even though persisted counter was only 100.
	counter := uint64(100)
	active := true
	start := now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			fmt.Fprint(w, `{"version":"fixture"}`)
		case "/proxies":
			fmt.Fprint(w, `{"proxies":{}}`)
		case "/providers/proxies":
			fmt.Fprint(w, `{"providers":{}}`)
		case "/connections":
			rows := []Data{}
			if active {
				rows = append(rows, Data{"id": "live", "start": start, "chains": []string{"JP", "AI"}, "upload": 0, "download": counter})
			}
			_ = json.NewEncoder(w).Encode(Data{"connections": rows})
		}
	}))
	defer server.Close()
	bk := Backend{ID: "poll-reset", URL: server.URL, Connections: true}
	live, e := openHistory(t.TempDir(), bk, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	live.poll(context.Background(), bk)
	counter = 150
	live.poll(context.Background(), bk)
	counter = 110
	live.poll(context.Background(), bk)
	active = false
	live.poll(context.Background(), bk)
	active = true
	counter = 200
	live.poll(context.Background(), bk)
	p, e := live.page("", "", "connection", "", 10, nil)
	if e != nil {
		t.Fatal(e)
	}
	ev := p["events"].([]Event)
	if len(ev) != 3 || ev[1].Data["counterResetObserved"] != true || ev[0].Data["connectionReappeared"] != true {
		t.Fatal("hidden reset/reappearance was coalesced", ev)
	}
}

func TestMigrationHardBudgetAndBoundedLegacyLine(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "limit"}
	g := &history{id: b.ID}
	ts := now()
	var raw bytes.Buffer
	for i := 0; i < 300; i++ {
		var label strings.Builder
		for j := 0; j < 80; j++ {
			label.WriteString(digest(fmt.Sprintf("%d-%d", i, j)))
		}
		v := g.event("group", ts, ts, fmt.Sprint(i), Data{"group": label.String(), "now": "a"})
		raw.Write(encoded(v))
		raw.WriteByte('\n')
	}
	legacy := filepath.Join(dir, b.ID+".jsonl")
	if e := os.WriteFile(legacy, raw.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := openHistory(dir, b, 65536); e == nil {
		t.Fatal("over-budget migration published")
	}
	after, _ := os.ReadFile(legacy)
	if !bytes.Equal(raw.Bytes(), after) {
		t.Fatal("legacy changed after refusal")
	}
	if _, e := os.Stat(filepath.Join(dir, b.ID+".journal")); !os.IsNotExist(e) {
		t.Fatal("over-budget active file exists")
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".recorder-migrate-limit-*")); len(matches) != 0 {
		t.Fatal("migration scratch leaked")
	}
	large := bytes.Repeat([]byte("x"), frameRawLimit+100)
	large = append(large, '\n')
	legacy2 := filepath.Join(dir, "long-line.jsonl")
	if e := os.WriteFile(legacy2, large, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := openHistory(dir, Backend{ID: "long-line"}, 8<<20); e == nil {
		t.Fatal("oversized row accepted")
	}
	after, _ = os.ReadFile(legacy2)
	if !bytes.Equal(large, after) {
		t.Fatal("large original row changed")
	}
	if e := ensureScratch(dir, 1<<62); e == nil {
		t.Fatal("unavailable scratch reported free")
	}
}

func TestSegmentCanonicalRevisionAcrossBoundary(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "stale"}, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-time.Hour)
	at := func(s int) string { return timestamp(base.Add(time.Duration(s) * time.Second)) }
	old := h.event("operation", at(0), at(0), "", Data{"outcome": "accepted"})
	old.ID = "op:revision"
	marker := h.event("controller", at(0), at(0), "version", Data{"version": "recent"})
	if e = h.commit([]row{old, marker}, at(0)); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	latest := old
	latest.Observed = at(1)
	latest.Data = Data{"outcome": "verified"}
	if e = h.commit([]row{latest}, at(1)); e != nil {
		t.Fatal(e)
	}
	p, e := h.page("", at(0), "", "", 10, nil)
	if e != nil || len(p["events"].([]Event)) != 1 || p["events"].([]Event)[0].ID != marker.ID {
		t.Fatal("older revision resurrected", p, e)
	}
	p, e = h.page("", "", "operation", "", 10, nil)
	if e != nil || len(p["events"].([]Event)) != 1 || p["events"].([]Event)[0].Data["outcome"] != "verified" {
		t.Fatal("canonical revision lost", p, e)
	}
}
func TestDiagnosticRetentionCannotConfirmStaleDenominatorOrHealth(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "diagnostic-retention"}, 65536)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC()
	at := func(s int) string { return timestamp(base.Add(time.Duration(s) * time.Second)) }
	target := "https://fixture.invalid"
	rows := []row{
		h.event("summary", at(-100), at(-20), "retained-rollup", Data{"detailDroppedThrough": at(-60)}),
		h.event("coverage", at(0), at(0), "coverage:providers", Data{"stream": "providers", "state": "ok"}),
	}
	for _, x := range []struct {
		name               string
		membership, health int
	}{{"old-members", -80, -10}, {"old-health", -10, -80}, {"fresh-both", -10, -10}} {
		rows = append(rows, h.event("provider", at(x.membership), at(x.membership), x.name, Data{"provider": x.name, "members": []string{"a"}}))
		rows = append(rows, h.event("health", at(x.health), at(x.health), x.name, Data{"provider": x.name, "node": "a", "target": target, "success": true}))
	}
	if e = h.commit(rows, at(0)); e != nil {
		t.Fatal(e)
	}
	h, e = openHistory(filepath.Dir(h.path), Backend{ID: "diagnostic-retention"}, 65536)
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range []struct {
		name, state, classification string
		incomplete                  bool
	}{
		{"old-members", "retention_incomplete", "insufficient_membership_coverage", false},
		{"old-health", "observed", "insufficient_retention_coverage", true},
		{"fresh-both", "observed", "all_members_passed_this_target", false},
	} {
		r := h.diagnose(x.name, target, at(0), 300)
		if r["membershipState"] != x.state || r["classification"] != x.classification || r["passed"] != 1 || r["healthRetentionIncomplete"] != x.incomplete || len(r["evidenceIds"].([]string)) != 1 {
			t.Fatalf("%s: %+v", x.name, r)
		}
	}
}

func TestAggregateSnapshotSurvivesJournalReplacement(t *testing.T) {
	h, err := openHistory(t.TempDir(), Backend{ID: "snapshot"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	ts := now()
	point := func(id string, count uint64) row {
		return h.event("connection", ts, ts, "conn:"+id, Data{"connectionId": id, "start": ts, "download": count, "upload": uint64(1)})
	}
	obsolete := point("obsolete", 2)
	if err = h.commit([]row{point("before", 9), obsolete}, ts); err != nil {
		t.Fatal(err)
	}
	// A globally newer revision after the query window must still suppress
	// the old row. Create the same legacy revision case as the page test.
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	when, _ := time.Parse(time.RFC3339Nano, ts)
	obsolete.Observed = timestamp(when.Add(time.Second))
	if _, err = appendRawBatch(f, []row{obsolete}); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	h, err = openHistory(filepath.Dir(h.path), Backend{ID: "snapshot"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, release, err := h.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err = h.commit([]row{point("after", 15)}, ts); err != nil {
		t.Fatal(err)
	}
	if err = h.sealActive(); err != nil {
		t.Fatal("rolling blocked by query snapshot", err)
	}
	r, err := snapshot.aggregateSnapshot(context.Background(), snapshot.reader, ts, ts, nil)
	if err != nil || r["samples"] != 1 || r["storageError"] != false {
		t.Fatal("old snapshot unreadable", r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = snapshot.aggregateSnapshot(ctx, snapshot.reader, ts, ts, nil); err != context.Canceled {
		t.Fatal("canceled scan did not stop", err)
	}
	if _, err = h.aggregateContext(ctx, ts, ts, nil); err != context.Canceled {
		t.Fatal("canceled query did not stop", err)
	}
	r, err = h.aggregateContext(context.Background(), ts, ts, nil)
	if err != nil || r["samples"] != 2 || r["storageError"] != false {
		t.Fatal("live query failed after cancellation", r, err)
	}
}
