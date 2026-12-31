package recorder

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLosslessJournalMigrationAndCursor(t *testing.T) {
	dir := t.TempDir()
	id := "legacy"
	base := time.Now().UTC().Add(-time.Hour)
	generator := &history{id: id}
	var original bytes.Buffer
	var events []row
	for i := 0; i < 100; i++ {
		ts := timestamp(base.Add(time.Duration(i) * time.Second))
		v := generator.event("connection", ts, ts, "conn:"+ts, Data{"connectionId": ts, "download": uint64(1<<63) + uint64(i), "chains": []string{"JP", "Smart"}, "host": "example.invalid"})
		events = append(events, v)
		original.Write(encoded(v))
		original.WriteByte('\n')
	}
	legacy := filepath.Join(dir, id+".jsonl")
	if e := os.WriteFile(legacy, original.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	h, e := openHistory(dir, Backend{ID: id}, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(legacy)
	if !bytes.Equal(raw, original.Bytes()) {
		t.Fatal("legacy changed")
	}
	var replay bytes.Buffer
	e = h.walk(h.frames, func(v row) error { replay.Write(encoded(v)); replay.WriteByte('\n'); return nil })
	if e != nil || !bytes.Equal(replay.Bytes(), original.Bytes()) {
		t.Fatal("row precision or order changed", e)
	}
	cursor := ""
	count := 0
	for {
		result, e := h.page("", "", "connection", cursor, 7, nil)
		if e != nil {
			t.Fatal(e)
		}
		for _, v := range result["events"].([]Event) {
			if v.ID != events[len(events)-1-count].ID {
				t.Fatal("unstable cursor")
			}
			count++
		}
		cursor = result["nextCursor"].(string)
		if cursor == "" {
			break
		}
	}
	if count != 100 {
		t.Fatal(count)
	}
	// A legacy writer after migration must never silently fork authority.
	f, e := os.OpenFile(legacy, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.WriteString("\n")
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = openHistory(dir, Backend{ID: id}, 1<<20); e == nil {
		t.Fatal("legacy divergence accepted")
	}
}

func TestJournalTornTailAndCompleteCorruption(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "recovery"}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	ts := now()
	old := h.event("health", ts, ts, "series", Data{"node": "a", "success": false, "delayMs": 0})
	if e = h.commit([]row{old}, ts); e != nil {
		t.Fatal(e)
	}
	// Simulate process termination midway through a frame write.
	f, e := os.OpenFile(h.path, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	var hdr [frameHeaderSize]byte
	binary.BigEndian.PutUint32(hdr[:4], 300)
	binary.BigEndian.PutUint32(hdr[4:8], 1000)
	binary.BigEndian.PutUint32(hdr[8:12], crc32.ChecksumIEEE(hdr[:8]))
	_, _ = f.Write(hdr[:])
	_, _ = f.Write([]byte{1, 2, 3})
	f.Close()
	h, e = openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	p, e := h.page("", "", "health", "", 10, nil)
	if e != nil || len(p["events"].([]Event)) != 1 || p["events"].([]Event)[0].ID != old.ID {
		t.Fatal("complete row lost", e)
	}
	tails, e := filepath.Glob(h.path + ".torn-*")
	if e != nil || len(tails) != 1 {
		t.Fatal("original torn suffix not preserved", e)
	}
	suffix, e := os.ReadFile(tails[0])
	if e != nil || !bytes.Equal(suffix, append(hdr[:], 1, 2, 3)) {
		t.Fatal("preserved suffix differs", e)
	}
	c, e := h.page("", "", "coverage", "", 10, nil)
	if e != nil || len(c["events"].([]Event)) != 1 || c["events"].([]Event)[0].Data["reason"] != "torn_frame_recovered" {
		t.Fatal("missing durable repair marker", e)
	}
	// A complete checksum-invalid frame is not a torn tail: fail closed.
	raw, e := os.ReadFile(h.path)
	if e != nil {
		t.Fatal(e)
	}
	raw[len(raw)-1] ^= 1
	if e = os.WriteFile(h.path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = openHistory(dir, b, 1<<20); e == nil {
		t.Fatal("corruption silently removed")
	}
	after, _ := os.ReadFile(h.path)
	if !bytes.Equal(raw, after) {
		t.Fatal("corrupted source destroyed")
	}
}

func TestJournalWriterLockAndMigrationRefusal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "device.lock")
	f, e := lockJournal(path)
	if e != nil {
		t.Fatal(e)
	}
	if g, e := lockJournal(path); e == nil {
		g.Close()
		t.Fatal("accepted competing writer")
	}
	f.Close()
	g, e := lockJournal(path)
	if e != nil {
		t.Fatal(e)
	}
	g.Close()
	legacy := filepath.Join(dir, "bad.jsonl")
	data := []byte("{")
	if e = os.WriteFile(legacy, data, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = openHistory(dir, Backend{ID: "bad"}, 65536); e == nil {
		t.Fatal("migrated incomplete legacy")
	}
	if _, e = os.Stat(filepath.Join(dir, "bad.journal")); !os.IsNotExist(e) {
		t.Fatal("partial migration became authority")
	}
	raw, _ := os.ReadFile(legacy)
	if !bytes.Equal(raw, data) {
		t.Fatal("original legacy modified")
	}
}

func TestObservedCounterAggregationNeverAssignsUncertainIntervals(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "routes"}, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-time.Hour)
	from := timestamp(base)
	to := timestamp(base.Add(10 * time.Minute))
	var events []row
	covered := timestamp(base.Add(-2 * time.Minute))
	events = append(events, h.event("coverage", covered, covered, "coverage:connections", Data{"stream": "connections", "state": "ok"}))
	add := func(id string, minutes int, start, leaf string, down uint64) {
		ts := timestamp(base.Add(time.Duration(minutes) * time.Minute))
		events = append(events, h.event("connection", ts, ts, "conn:"+id, Data{"connectionId": id, "start": start, "chains": []string{leaf, "Smart", "AI"}, "providerChains": []string{"airport", "", ""}, "upload": uint64(0), "download": down}))
	}
	oldStart := timestamp(base.Add(-time.Hour))
	add("a", -1, oldStart, "jp", 100)
	add("a", 1, oldStart, "jp", 190)                           // crosses left boundary: no assigned delta
	add("a", 2, oldStart, "jp", 250)                           // exactly 60 observed delta
	add("a", 3, oldStart, "us", 400)                           // changed route: 150 not assigned
	add("a", 4, oldStart, "us", 405)                           // exactly 5 observed delta
	add("a", 5, oldStart, "us", 5)                             // reset, not assigned
	add("b", 6, timestamp(base.Add(6*time.Minute)), "jp", 77)  // first observation, separate
	add("b", 7, timestamp(base.Add(6*time.Minute)), "jp", 100) // exactly 23 observed delta
	if e = h.commit(events, to); e != nil {
		t.Fatal(e)
	}
	res := h.aggregate(from, to, map[string]string{"group": "AI", "provider": "airport"})
	buckets := res["routes"].([]*routeBucket)
	if len(buckets) != 2 || res["changedRouteIntervalsExcluded"] != 1 || res["counterResetIntervalsExcluded"] != 1 {
		t.Fatal("incorrect interval classification", res)
	}
	for _, b := range buckets {
		if b.Node == "jp" && (b.DeltaDownload != 83 || b.FirstDownload != 77 || b.Excluded != 1) {
			t.Fatal("incorrect JP bucket", b)
		}
		if b.Node == "us" && (b.DeltaDownload != 5 || b.FirstDownload != 0 || b.Excluded != 2) {
			t.Fatal("incorrect US bucket", b)
		}
	}
	page, e := h.page(from, to, "connection", "", 100, map[string]string{"group": "Smart", "node": "jp"})
	if e != nil || len(page["events"].([]Event)) != 4 {
		t.Fatal("actual chain filter mismatch", e)
	}
}

func TestCompleteFrameBeforeIndexAndStaleTempRecovery(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "complete"}
	h, e := openHistory(dir, b, 65536)
	if e != nil {
		t.Fatal(e)
	}
	ts := now()
	v := h.event("health", ts, ts, "test", Data{"node": "a", "success": true, "delayMs": 1})
	// Simulate a successful frame write followed by immediate process death,
	// before the current process updates its memory index.
	f, e := os.OpenFile(h.path, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = appendRawBatch(f, []row{v}); e != nil {
		t.Fatal(e)
	}
	if e = f.Sync(); e != nil {
		t.Fatal(e)
	}
	f.Close()
	again, e := openHistory(dir, b, 65536)
	if e != nil {
		t.Fatal(e)
	}
	if !again.has(v) {
		t.Fatal("successful unindexed frame lost")
	}
	if e = again.commit([]row{v}, ts); e != nil {
		t.Fatal(e)
	}
	res, e := again.page("", "", "health", "", 10, nil)
	if e != nil || len(res["events"].([]Event)) != 1 {
		t.Fatal("successful frame duplicated", e)
	}
	stale := filepath.Join(dir, ".recorder-compact-complete-abcd")
	unrelated := filepath.Join(dir, ".recorder-compact-other-abcd")
	for _, p := range []string{stale, unrelated} {
		if e = os.WriteFile(p, []byte(journalMagic), 0600); e != nil {
			t.Fatal(e)
		}
	}
	cleanupJournalTemps(dir, b.ID)
	if _, e = os.Stat(stale); !os.IsNotExist(e) {
		t.Fatal("known orphan remains")
	}
	if _, e = os.Stat(unrelated); e != nil {
		t.Fatal("unrelated file changed")
	}
}

func TestPressureKeepsSparseEvidenceAndReportsUncertainLateHistory(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "pressure"}, 65536)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-2 * time.Hour)
	first := timestamp(base)
	action := h.event("operation", first, first, "", Data{"group": "AI", "outcome": "accepted", "requested": "JP"})
	action.ID = "op:pressure-op"
	fail := h.event("health", first, first, "critical", Data{"node": "critical", "provider": "airport", "target": "https://fixture.invalid/", "delayMs": 0, "success": false})
	cov := h.event("coverage", first, first, "coverage:connections", Data{"state": "error", "stream": "connections", "reason": "unreachable"})
	if e = h.commit([]row{action, fail, cov}, first); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 200; i++ {
		ts := timestamp(base.Add(time.Duration(i+1) * time.Second))
		var batch []row
		for j := 0; j < 8; j++ {
			unique := digest(ts + string(rune(j)))
			batch = append(batch, h.event("connection", ts, ts, unique, Data{"connectionId": unique, "chains": []string{"JP", "AI"}, "providerChains": []string{"airport", ""}, "host": unique + ".invalid", "rule": "DOMAIN", "upload": uint64(j), "download": uint64(i * j), "start": ts}))
		}
		if e = h.commit(batch, ts); e != nil {
			t.Fatal(e)
		}
		if h.totalBytes() > 65536 {
			t.Fatal("over cap")
		}
	}
	raw, e := os.ReadFile(h.path + ".retention")
	if e != nil {
		t.Fatal(e)
	}
	var mark retentionMark
	if e = json.Unmarshal(raw, &mark); e != nil || mark.PendingSummary != "" || h.pendingSummary != "" {
		t.Fatal("successful pressure left interruption marker", mark, e)
	}
	res, e := h.page("", "", "operation", "", 10, nil)
	if e != nil || len(res["events"].([]Event)) != 1 {
		t.Fatal("sparse receipt lost", e)
	}
	res, e = h.page("", "", "health", "", 10, nil)
	if e != nil || len(res["events"].([]Event)) != 1 {
		t.Fatal("failure lost", e)
	}
	res, e = h.page("", "", "coverage", "", 10, nil)
	if e != nil || len(res["events"].([]Event)) == 0 {
		t.Fatal("coverage incident lost", e)
	}
	foundRouteSummary := false
	sums, e := h.page("", "", "summary", "", 100, nil)
	if e == nil {
		for _, v := range sums["events"].([]Event) {
			if v.Data["routeSamples"] != nil {
				foundRouteSummary = true
			}
		}
	}
	if e != nil || !foundRouteSummary {
		t.Fatal("no visible route summary", e)
	}
	// A late sample can still be useful even after its series was compacted.
	var late []row
	h.proxy(&late, proxy{Name: "late", TestURL: "https://fixture.invalid/", History: []healthSample{{Time: first, Delay: 13}}}, "airport", now())
	if len(late) != 1 || late[0].Data["retentionUncertain"] != true {
		t.Fatal("late sample silently lost or overstated", late)
	}
	if e = h.commit(late, now()); e != nil {
		t.Fatal(e)
	}
	var roll dayRollup
	roll.ingest(late[0])
	if len(roll.health) != 0 {
		t.Fatal("ambiguous archived result counted anew")
	}
}

func TestOfflineLegacyExportIsExactAndNoClobber(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "export"}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	ts := now()
	v := h.event("connection", ts, ts, "export", Data{"connectionId": "id", "download": uint64(1<<63) + 99, "chains": []string{"JP", "AI"}})
	if e = h.commit([]row{v}, ts); e != nil {
		t.Fatal(e)
	}
	output := filepath.Join(dir, "offline.jsonl")
	lock, e := lockJournal(filepath.Join(dir, b.ID+".lock"))
	if e != nil {
		t.Fatal(e)
	}
	if e = exportLegacyJournal(dir, b, output); e == nil {
		t.Fatal("export allowed during writer")
	}
	lock.Close()
	if e = exportLegacyJournal(dir, b, output); e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(output)
	if e != nil || !bytes.Equal(raw, append(encoded(v), '\n')) {
		t.Fatal("lossy export", e)
	}
	if e = exportLegacyJournal(dir, b, output); e == nil {
		t.Fatal("overwrote prior export")
	}
}
