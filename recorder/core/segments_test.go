package recorder

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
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
	root := t.TempDir()
	dir := filepath.Join(root, "history")
	b := Backend{ID: "legacy-large", URL: "http://127.0.0.1:9090", Read: strings.Repeat("r", 32), Receipt: strings.Repeat("s", 32)}
	config := filepath.Join(root, "config.json")
	if e := save(config, Config{Version: 1, Listen: addr, Collector: "fixture", Interval: 30, Budget: 1 << 20, Backends: []Backend{b}}); e != nil {
		t.Fatal(e)
	}
	h, e := openHistory(dir, b, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	// Model an existing ZRJ3 writer, rather than the new default header.
	old, e := os.OpenFile(h.path, os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = old.WriteAt([]byte(journalMagic), 0); e != nil {
		old.Close()
		t.Fatal(e)
	}
	old.Close()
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
	var report bytes.Buffer
	if e = offlineCheckCommand([]string{"verify", "--config", config, "--id", b.ID}, &report); e != nil {
		t.Fatal("verify during migration", e)
	}
	var result Data
	if e = json.Unmarshal(report.Bytes(), &result); e != nil || result["rows"] != float64(302) {
		t.Fatal("duplicate or lost offline rows", report.String(), e)
	}
	pendingExport := filepath.Join(root, "pending-export.jsonl")
	if e = exportLegacyJournal(dir, b, pendingExport); e != nil {
		t.Fatal("export during migration", e)
	}
	pendingBytes, e := os.ReadFile(pendingExport)
	if e != nil || !bytes.Equal(pendingBytes, original.Bytes()) {
		t.Fatal("duplicate or changed offline export", e)
	}
	if after, e = fileSHA(h.path); e != nil || after != sourceSHA {
		t.Fatal("offline inspection changed source", e)
	}
	if _, e = os.Stat(migrationMarker(h.path)); e != nil {
		t.Fatal("offline inspection changed generation", e)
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

func TestSegmentPressureSupersedesLegacyHealthFloor(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "health-floor"}, 1<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-time.Hour)
	first := timestamp(base)
	later := timestamp(base.Add(5 * time.Minute))
	var rows []row
	p := proxy{Name: "node", TestURL: "https://fixture.invalid/", History: []healthSample{{Time: later, Delay: 20}}}
	h.proxy(&rows, p, "airport", later)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	health := rows[0]
	summary := h.event("summary", first, first, "", Data{"healthFloors": map[string]string{health.Key: first}, "detailDroppedThrough": first})
	var label strings.Builder
	for j := 0; j < 600; j++ {
		label.WriteString(digest(fmt.Sprint(j)))
	}
	filler := h.event("connection", first, first, "filler", Data{"host": label.String()})
	if e = h.commit([]row{summary, filler}, first); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	if e = h.commit([]row{health}, later); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	incoming := h.budget - h.size - supportBytes(h.path) - 4096
	if _, e = h.expireSegments(now(), incoming); e != nil {
		t.Fatal(e)
	}
	if h.oldestDropped < later || h.healthFloors[health.Key] != first {
		t.Fatal("fixture did not supersede old floor", h.oldestDropped, h.healthFloors)
	}
	rows = nil
	h.proxy(&rows, p, "airport", now())
	if len(rows) != 1 || rows[0].ID != health.ID || rows[0].Data["retentionUncertain"] != true {
		t.Fatal("late replay counted as new", rows)
	}
	var roll dayRollup
	roll.ingest(rows[0])
	if len(roll.health) != 0 {
		t.Fatal("uncertain replay contributed to rollup")
	}
}

func TestLargePollRollsAtActiveTailLimit(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "large-poll"}, 64<<20)
	if e != nil {
		t.Fatal(e)
	}
	ts := now()
	var rows []row
	expected := map[string]bool{}
	for i := 0; i < 1400; i++ {
		var label strings.Builder
		for j := 0; j < 300; j++ {
			label.WriteString(digest(fmt.Sprintf("%d/%d", i, j)))
		}
		key := fmt.Sprintf("id-%d", i)
		row := h.event("connection", ts, ts, "conn:"+key, Data{"connectionId": key, "host": label.String(), "upload": uint64(i), "download": uint64(1<<63) + uint64(i)})
		rows = append(rows, row)
		expected[row.ID] = true
	}
	var oldPayload bytes.Buffer
	if _, e = appendRawBatch(&oldPayload, rows); e != nil {
		t.Fatal(e)
	}
	oldBytes := oldPayload.Len()
	if int64(oldBytes) <= h.activeLimit() {
		t.Fatal("fixture not beyond active limit", oldBytes)
	}
	oldPayload = bytes.Buffer{}
	if e = h.commit(rows, ts); e != nil {
		t.Fatal(e)
	}
	if len(h.segments) == 0 || h.size > h.activeLimit() {
		t.Fatal("large active tail", h.size, len(h.segments))
	}
	for _, m := range h.segments {
		if m.Size > h.activeLimit() {
			t.Fatal("large segment", m.Size)
		}
	}
	cursor := ""
	seen := map[string]bool{}
	for {
		p, e := h.page("", "", "connection", cursor, 1000, nil)
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range p["events"].([]Event) {
			if !expected[r.ID] || seen[r.ID] {
				t.Fatal("unexpected or duplicate row", r.ID)
			}
			seen[r.ID] = true
		}
		cursor = p["nextCursor"].(string)
		if cursor == "" {
			break
		}
	}
	if len(seen) != len(rows) {
		t.Fatal("lost rows", len(seen))
	}
	t.Logf("one poll compressed=%d B; sealed=%d active=%d B; %d exact rows", oldBytes, len(h.segments), h.size, len(seen))
}

func TestPressureInterruptionIsDurablyVisible(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "pressure-interrupt"}
	h, e := openHistory(dir, b, 65536)
	if e != nil {
		t.Fatal(e)
	}
	ts := now()
	var rows []row
	for i := 0; i < 20; i++ {
		var label strings.Builder
		for j := 0; j < 30; j++ {
			label.WriteString(digest(fmt.Sprintf("%d-%d", i, j)))
		}
		rows = append(rows, h.event("connection", ts, ts, fmt.Sprint(i), Data{"connectionId": fmt.Sprint(i), "host": label.String()}))
	}
	if e = h.commit(rows, ts); e != nil {
		t.Fatal(e)
	}
	if e = h.sealActive(); e != nil {
		t.Fatal(e)
	}
	preserved, e := h.expireSegments(ts, h.budget-h.size-supportBytes(h.path)-2048)
	if e != nil || len(preserved) == 0 || h.pendingSummary == "" {
		t.Fatal("fixture did not create pending summary", e, len(preserved), h.pendingSummary)
	}
	// The process stops before append/sync; the in-memory preserved rows
	// never reached disk. Reopen must disclose the potential summary loss.
	again, e := openHistory(dir, b, 65536)
	if e != nil {
		t.Fatal(e)
	}
	if again.summaryDropped < ts || again.oldestDropped < ts {
		t.Fatal("interrupted loss not disclosed", again.summaryDropped, again.oldestDropped)
	}
}

// Real recording-shaped history: repeated connection metadata, full-width
// counters, an operation revision, changing routes/coverage and unknown data.
// Compare raw offline export, canonical API pages, aggregation, old/new
// segments, a live snapshot, an interrupted seal and derived index recovery.
func TestLosslessCompactSegmentHistory(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "compact"}
	h, e := openHistory(dir, b, 16<<20)
	if e != nil {
		t.Fatal(e)
	}
	// Model an existing ZRJ3 writer, rather than the new default header.
	old, e := os.OpenFile(h.path, os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = old.WriteAt([]byte(journalMagic), 0); e != nil {
		old.Close()
		t.Fatal(e)
	}
	old.Close()
	base := time.Now().UTC().Truncate(time.Hour).Add(-2 * time.Hour)
	at := func(i int) string { return timestamp(base.Add(time.Duration(i) * 30 * time.Second)) }
	previous := timestamp(base.Add(-time.Hour))
	if e = h.commit([]row{h.event("coverage", previous, previous, "coverage:connections", Data{"stream": "connections", "state": "ok"})}, previous); e != nil {
		t.Fatal(e)
	}
	const n = 100
	meta := make([]string, n)
	for i := range meta {
		for j := 0; j < 30; j++ {
			meta[i] += digest(fmt.Sprintf("%d/%d", i, j))
		}
	}
	for p := 0; p < 30; p++ {
		var batch []row
		for i := 0; i < n; i++ {
			key := fmt.Sprintf("conn:%d", i)
			d := Data{"connectionId": key, "host": meta[i], "start": at(0), "chains": []string{"node", "AI"}, "upload": uint64(1<<63) + uint64(p), "download": uint64(1<<63) + uint64(p*10+i), "future": Data{"arbitrary": []any{true, "new-field", json.Number("18446744073709551615")}}}
			if p >= 15 {
				d["chains"] = []string{"another-node", "AI"}
			}
			if p == 15 {
				d["counterResetObserved"] = true
				d["connectionReappeared"] = true
			}
			batch = append(batch, h.event("connection", at(p), at(p), key, d))
		}
		if p == 2 || p == 20 {
			v := h.event("operation", at(2), at(p), "", Data{"requested": "node", "outcome": fmt.Sprintf("%d", p)})
			v.ID = "op:revision"
			batch = append(batch, v)
		}
		if p == 15 {
			batch = append(batch, h.event("coverage", at(p), at(p), "coverage:connections", Data{"stream": "connections", "state": "partial"}))
		}
		if e = h.commit(batch, at(p)); e != nil {
			t.Fatal(e)
		}
	}
	if len(h.segments) != 1 || h.size < 64<<10 {
		t.Fatal("fixture did not produce an old segment and compactable tail")
	}
	oldSize := h.size
	export := func(name string) []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if e := exportLegacyJournal(dir, b, path); e != nil {
			t.Fatal(e)
		}
		raw, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return raw
	}
	before := export("before.jsonl")
	view, release, e := h.snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	beforePage, e := view.pageSnapshot(context.Background(), "", "", "", "", 200, nil)
	if e != nil {
		t.Fatal(e)
	}
	beforeAggregate := h.aggregate(at(0), at(29), nil, 30)
	if e = h.compactActive(); e != nil {
		t.Fatal(e)
	}
	if h.size >= oldSize*3/4 {
		t.Fatalf("expected useful compression on repeated metadata: %d -> %d", oldSize, h.size)
	}
	f, e := os.Open(h.path)
	if e != nil {
		t.Fatal(e)
	}
	var header [frameHeaderSize]byte
	magic, _, he := journalHeader(f)
	_, e = f.ReadAt(header[:], int64(journalHeaderSize))
	f.Close()
	if he != nil || magic != compactJournalMagic {
		t.Fatal("new active journal format not identified", he)
	}
	if e != nil || binary.BigEndian.Uint32(header[:4])&compactFrameFlag == 0 {
		t.Fatal("compact frame format not identified", e)
	}
	// A concurrent snapshot created before the atomic active-file replacement
	// can still read its exact original physical offsets.
	snapPage, e := view.pageSnapshot(context.Background(), "", "", "", "", 200, nil)
	if e != nil || !bytes.Equal(encoded(snapPage["events"]), encoded(beforePage["events"])) {
		t.Fatal("snapshot changed across compact publication", e)
	}
	if !bytes.Equal(before, export("interrupted.jsonl")) {
		t.Fatal("raw export changed after compact publication before seal")
	}
	// Simulate a crash after active replacement but before seal.
	reopened, e := openHistory(dir, b, 16<<20)
	if e != nil {
		t.Fatal(e)
	}
	if e = reopened.sealActive(); e != nil {
		t.Fatal(e)
	}
	if len(reopened.segments) != 2 {
		t.Fatal("mixed archive lost a segment")
	}
	if e = os.Remove(segmentPath(reopened.segmentDir(), 1) + ".idx"); e != nil {
		t.Fatal(e)
	}
	reopened, e = openHistory(dir, b, 16<<20)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(before, export("sealed.jsonl")) {
		t.Fatal("mixed archive raw export changed")
	}
	afterPage, e := reopened.page("", "", "", "", 200, nil)
	if e != nil || !bytes.Equal(encoded(afterPage["events"]), encoded(beforePage["events"])) || beforePage["nextCursor"] != afterPage["nextCursor"] {
		t.Fatal("page changed", e)
	}
	afterAggregate := reopened.aggregate(at(0), at(29), nil, 30)
	if !bytes.Equal(encoded(beforeAggregate), encoded(afterAggregate)) {
		t.Fatal("aggregate changed")
	}
	ops, e := reopened.page("", "", "operation", "", 100, nil)
	if e != nil || len(ops["events"].([]Event)) != 1 || ops["events"].([]Event)[0].Data["outcome"] != "20" {
		t.Fatal("canonical receipt revision changed", e)
	}
	t.Logf("compact fixture: active bytes=%d -> %d, rows=%d", oldSize, reopened.segments[1].Size, reopened.rowCount)
}

func TestCompactFrameBoundsAndCorruption(t *testing.T) {
	enc, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
	if e != nil {
		t.Fatal(e)
	}
	defer enc.Close()
	raw := []byte("{\"opaque\":123}\n")
	var buf bytes.Buffer
	if _, e = writeCompactFrame(&buf, enc, raw); e != nil {
		t.Fatal(e)
	}
	_, roundtrip, e := readFrameRaw(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()))
	if e != nil || !bytes.Equal(raw, roundtrip) {
		t.Fatal("raw roundtrip", e)
	}
	corrupt := bytes.Clone(buf.Bytes())
	corrupt[len(corrupt)-1] ^= 1
	if _, _, e = readFrameRaw(bytes.NewReader(corrupt), 0, int64(len(corrupt))); e == nil {
		t.Fatal("compact checksum corruption accepted")
	}
	for _, declared := range []uint32{1, compactRawLimit + 1} {
		corrupt = bytes.Clone(buf.Bytes())
		binary.BigEndian.PutUint32(corrupt[4:8], declared)
		binary.BigEndian.PutUint32(corrupt[8:12], crc32.ChecksumIEEE(corrupt[:8]))
		if _, _, e = readFrameRaw(bytes.NewReader(corrupt), 0, int64(len(corrupt))); e == nil {
			t.Fatal("invalid compact raw size accepted")
		}
	}
	if _, _, e = readFrameRaw(bytes.NewReader(buf.Bytes()[:buf.Len()-1]), 0, int64(buf.Len()-1)); e != io.ErrUnexpectedEOF {
		t.Fatal("truncated frame not detected", e)
	}
}

// A selective read of a compact block may skip the expensive payloads of
// unrelated rows, but only after sealing has checked prefix semantics. A
// noncanonical layout uses full decoding and physical ordinals never change.
func TestCompactMaskedReadPreservesKindAndOrdinals(t *testing.T) {
	ts := timestamp(time.Now())
	h := history{id: "masked"}
	conn := h.event("connection", ts, ts, "", Data{"future": "opaque"})
	health := h.event("health", ts, ts, "", Data{"node": "n"})
	noncanonical := fmt.Sprintf("{\"kind\":\"health\",\"backendId\":\"masked\",\"id\":\"custom\",\"at\":%q,\"observedAt\":%q,\"data\":{}}", ts, ts)
	raw := append(append(append(encoded(conn), '\n'), []byte(noncanonical+"\n")...), append(encoded(health), '\n')...)
	enc, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
	if e != nil {
		t.Fatal(e)
	}
	defer enc.Close()
	var buf bytes.Buffer
	if _, e = writeCompactFrame(&buf, enc, raw); e != nil {
		t.Fatal(e)
	}
	if _, e = readFrame(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()), h.id, true, nil); e != nil {
		t.Fatal(e)
	}
	var matches []int
	if _, e = readFrame(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()), h.id, false, func(v row) error {
		if v.Kind == "health" {
			matches = append(matches, v.ordinal)
		}
		return nil
	}, kindBit("health")); e != nil || len(matches) != 2 || matches[0] != 1 || matches[1] != 2 {
		t.Fatal("masked compact row offsets changed", matches, e)
	}
	// JSON permits a duplicate field; the decoder uses the last value. A
	// conflicting recognized prefix is not eligible for compact publication.
	raw = append(encoded(conn)[:len(encoded(conn))-1], []byte(",\"kind\":\"health\"}\n")...)
	buf.Reset()
	if _, e = writeCompactFrame(&buf, enc, raw); e != nil {
		t.Fatal(e)
	}
	if _, e = readFrame(bytes.NewReader(buf.Bytes()), 0, int64(buf.Len()), h.id, true, nil); e != errCompactPrefix {
		t.Fatal("conflicting kind prefix was not rejected", e)
	}
}

func TestCompactScanBudgetChargesCachedBlockOnlyOnce(t *testing.T) {
	h := history{id: "cache"}
	ts := timestamp(time.Now())
	raw := append(encoded(h.event("health", ts, ts, "", Data{"node": "n"})), '\n')
	enc, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
	if e != nil {
		t.Fatal(e)
	}
	defer enc.Close()
	var buf bytes.Buffer
	n, e := writeCompactFrame(&buf, enc, raw)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = writeCompactFrame(&buf, enc, raw); e != nil {
		t.Fatal(e)
	}
	fm := journalFrame{size: n, compact: true}
	scan := &journalScanBudget{ctx: context.Background(), bytes: n, frames: 1, cacheLimit: n}
	visit := func(v row) error { return nil }
	if _, e = scan.readFrame(bytes.NewReader(buf.Bytes()), fm, h.id, visit, kindBit("health")); e != nil {
		t.Fatal(e)
	}
	// No source reader is supplied on the second lookup: a cache hit must
	// not access the original file, and the physical-read budget is spent.
	if _, e = scan.readFrame(nil, fm, h.id, visit, kindBit("health")); e != nil {
		t.Fatal("cached compact block consumed physical budget", e)
	}
	fm.offset = n
	if _, e = scan.readFrame(bytes.NewReader(buf.Bytes()), fm, h.id, visit, kindBit("health")); e != errJournalScanLimit {
		t.Fatal("uncached read exceeded scan budget", e)
	}
}
