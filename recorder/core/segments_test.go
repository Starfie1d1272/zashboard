package recorder

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNinetyDaySegmentRetentionAndReopen(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "days"}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -95)
	at := func(i int) string { return timestamp(base.AddDate(0, 0, i)) }
	for i := 0; i <= 95; i++ {
		ts := at(i)
		r := h.event("connection", ts, ts, "conn:daily", Data{"connectionId": "daily", "start": at(0), "chains": []string{"node", "AI"}, "download": uint64(i), "upload": uint64(0)})
		if e = h.commit([]row{r}, ts); e != nil {
			t.Fatal(e)
		}
		if h.totalBytes() > h.budget {
			t.Fatal("physical cap exceeded", h.totalBytes())
		}
	}
	if len(h.segments) != 90 || len(h.frames) != 1 || h.oldestDropped != at(4) {
		t.Fatal("unexpected retained segments", len(h.segments), len(h.frames), h.oldestDropped)
	}
	h, e = openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	if len(h.frames) != 1 || len(h.segments) != 90 || h.rowCount != 91 {
		t.Fatal("reopen lost catalog/state", len(h.frames), len(h.segments), h.rowCount)
	}
	seen := map[string]bool{}
	cursor := ""
	last := ""
	for {
		p, e := h.page("", "", "connection", cursor, 7, nil)
		if e != nil {
			t.Fatal(e)
		}
		retention := p["coverage"].(Data)["retention"].(Data)
		if retention["earliestRetainedAt"] != at(5) || retention["latestRetainedAt"] != at(95) || retention["targetDays"] != 90 || retention["bytes"] != h.totalBytes() {
			t.Fatal("incorrect actual retention", retention)
		}
		for _, v := range p["events"].([]Event) {
			if seen[v.ID] {
				t.Fatal("duplicate after cross-segment cursor")
			}
			seen[v.ID] = true
			last = v.Observed
		}
		cursor = p["nextCursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(seen) != 91 || last != at(5) {
		t.Fatal("90-day detail not retained", len(seen), last)
	}
	t.Logf("90-day fixture: %d sealed segments, %d events, %d physical bytes, active=%d bytes", len(h.segments), len(seen), h.totalBytes(), h.size)
}

func TestLegacyFrameMigrationInterruptedPublication(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "legacy-large"}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.OpenFile(h.path, os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-2 * time.Hour)
	var original bytes.Buffer
	oldHealth := h.event("health", timestamp(base), timestamp(base), "health:fixture", Data{"node": "n", "success": true, "delayMs": 12})
	for i := 0; i < 300; i++ {
		ts := timestamp(base.Add(time.Duration(i) * time.Second))
		var data strings.Builder
		for j := 0; j < 80; j++ {
			data.WriteString(digest(fmt.Sprintf("%d/%d", i, j)))
		}
		v := h.event("connection", ts, ts, "conn", Data{"connectionId": "id", "host": data.String(), "download": uint64(1<<63) + uint64(i), "upload": uint64(i)})
		batch := []row{v}
		if i == 0 {
			batch = append(batch, oldHealth)
		}
		if i == 299 {
			later := oldHealth
			later.Observed = ts
			batch = append(batch, later)
		}
		for _, r := range batch {
			original.Write(encoded(r))
			original.WriteByte(10)
		}
		if _, e = appendRawBatch(f, batch); e != nil {
			t.Fatal(e)
		}
	}
	f.Close()
	f, e = os.Open(h.path)
	if e != nil {
		t.Fatal(e)
	}
	h.frames, h.size, e = scanFrames(f, b.ID, false, nil)
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	h.legacyActive = true
	if h.size <= h.activeLimit() {
		t.Fatal("fixture not large enough")
	}
	sourceSHA, e := fileSHA(h.path)
	if e != nil {
		t.Fatal(e)
	}
	// Too small a new budget cannot publish a partial migration.
	h.budget = h.size
	if e = h.stageLegacySegments(); e == nil {
		t.Fatal("insufficient capacity accepted")
	}
	after, e := fileSHA(h.path)
	if e != nil || after != sourceSHA {
		t.Fatal("original changed on failed migration", e)
	}
	if _, e = os.Stat(h.segmentDir()); !os.IsNotExist(e) {
		t.Fatal("incomplete migration published")
	}
	// Stop after safe directory publication, before replacing the source.
	h.budget = 1 << 20
	if e = h.stageLegacySegments(); e != nil {
		t.Fatal(e)
	}
	after, e = fileSHA(h.path)
	if e != nil || after != sourceSHA {
		t.Fatal("original changed before committed migration", e)
	}
	if _, e = os.Stat(migrationMarker(h.path)); e != nil {
		t.Fatal("missing recovery marker", e)
	}
	h, e = openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	if len(h.segments) < 2 || h.size != int64(journalHeaderSize) || h.rowCount != 302 {
		t.Fatal("failed migration recovery", len(h.segments), h.size, h.rowCount)
	}
	if _, e = os.Stat(migrationMarker(h.path)); !os.IsNotExist(e) {
		t.Fatal("marker not retired")
	}
	output := filepath.Join(dir, "export.jsonl")
	if e = exportLegacyJournal(dir, b, output); e != nil {
		t.Fatal(e)
	}
	exported, e := os.ReadFile(output)
	if e != nil || !bytes.Equal(exported, original.Bytes()) {
		t.Fatal("legacy exact export mismatch", e)
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		p, e := h.page("", "", "connection", cursor, 100, nil)
		if e != nil {
			t.Fatal(e)
		}
		for _, v := range p["events"].([]Event) {
			if seen[v.ID] {
				t.Fatal("migrated duplicate")
			}
			seen[v.ID] = true
		}
		cursor = p["nextCursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(seen) != 300 {
		t.Fatal("migrated history unreadable", len(seen))
	}
	health, e := h.page("", "", "health", "", 10, nil)
	if e != nil || len(health["events"].([]Event)) != 1 || health["events"].([]Event)[0].Observed == oldHealth.Observed {
		t.Fatal("cross-segment health revision incorrect", health, e)
	}
	early, e := h.page("", oldHealth.Observed, "health", "", 10, nil)
	if e != nil || len(early["events"].([]Event)) != 0 {
		t.Fatal("old migrated revision resurrected by upper bound", early, e)
	}

	if h.totalBytes() > h.budget {
		t.Fatal("migration exceeds budget")
	}
	t.Logf("lossless migration: %d original rows, %d segments, %d bytes", h.rowCount, len(h.segments), h.totalBytes())
}

func TestSegmentSnapshotReadWhileRollingAndExpiring(t *testing.T) {
	dir := t.TempDir()
	h, e := openHistory(dir, Backend{ID: "concurrent"}, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-91 * 24 * time.Hour)
	ts := timestamp(base)
	point := func(ts string, n uint64) row {
		return h.event("connection", ts, ts, "conn", Data{"connectionId": "id", "start": ts, "download": n, "upload": uint64(0)})
	}
	if e = h.commit([]row{point(ts, 1)}, ts); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	mid := timestamp(base.Add(time.Hour))
	if e = h.commit([]row{point(mid, 2)}, mid); e != nil {
		t.Fatal(e)
	}
	view, release, e := h.snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	deferred := true
	defer func() {
		if deferred {
			release()
		}
	}()
	current := now()
	if e = h.commit([]row{point(current, 3)}, current); e != nil {
		t.Fatal(e)
	}
	p, e := view.pageSnapshot(context.Background(), "", "", "connection", "", 10, nil)
	if e != nil || len(p["events"].([]Event)) != 2 {
		t.Fatal("snapshot lost rows during rollover", p, e)
	}
	release()
	deferred = false
	if e = h.commit([]row{point(timestamp(time.Now().UTC().Add(time.Second)), 4)}, now()); e != nil {
		t.Fatal(e)
	}
	if len(h.segments) != 0 {
		t.Fatal("expired leased segments not reclaimed")
	}
	p, e = h.page("", "", "connection", "", 10, nil)
	if e != nil || len(p["events"].([]Event)) != 2 {
		t.Fatal("live rows changed", p, e)
	}
}

func TestExpiredCanonicalOperationDoesNotResurrect(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "revisions"}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-91 * 24 * time.Hour)
	ts := timestamp(base)
	newer := h.event("operation", ts, ts, "", Data{"outcome": "verified"})
	newer.ID = "op:clock-adjusted"
	if e = h.commit([]row{newer}, ts); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	older := newer
	older.Observed = timestamp(base.Add(-time.Second))
	older.Data = Data{"outcome": "accepted"}
	recent := now()
	marker := h.event("controller", recent, recent, "version", Data{"version": "latest"})
	// The physical newer shard contains the stale operation together with
	// current evidence. Aging the first shard must not promote the stale row.
	if e = h.commit([]row{older, marker}, recent); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	if _, e = h.expireSegments(recent, 0); e != nil {
		t.Fatal(e)
	}
	h, e = openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	r, e := h.page("", "", "operation", "", 10, nil)
	if e != nil || len(r["events"].([]Event)) != 0 {
		t.Fatal("expired canonical revision resurrected", r, e)
	}
	r, e = h.page("", "", "controller", "", 10, nil)
	if e != nil || len(r["events"].([]Event)) != 1 {
		t.Fatal("unrelated retained evidence lost", r, e)
	}
}
