package recorder

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// Optional original-history replay. Only aggregate metrics are emitted. The
// fixture stays local and is never required by CI or committed.
func TestLocalJournalBenchmark(t *testing.T) {
	path := os.Getenv("ZASHBOARD_RECORDER_BENCHMARK_JOURNAL")
	if path == "" {
		t.Skip("optional local benchmark")
	}
	src, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer src.Close()
	first, e := bufio.NewReader(src).ReadBytes('\n')
	if e != nil {
		t.Fatal(e)
	}
	var firstRow row
	if json.Unmarshal(first, &firstRow) != nil || firstRow.Backend == "" {
		t.Fatal("invalid fixture")
	}
	if _, e = src.Seek(0, io.SeekStart); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	legacy := filepath.Join(dir, firstRow.Backend+".jsonl")
	cp, e := os.Create(legacy)
	if e != nil {
		t.Fatal(e)
	}
	n, e := io.Copy(cp, src)
	if e != nil {
		t.Fatal(e)
	}
	if e = cp.Close(); e != nil {
		t.Fatal(e)
	}
	st := time.Now()
	h, e := openHistory(dir, Backend{ID: firstRow.Backend}, 32<<20)
	if e != nil {
		t.Fatal(e)
	}
	migration := time.Since(st)
	physical := h.totalBytes()
	h = nil
	runtime.GC()
	st = time.Now()
	h, e = openHistory(dir, Backend{ID: firstRow.Backend}, 32<<20)
	if e != nil {
		t.Fatal(e)
	}
	startup := time.Since(st)
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	status, _ := os.ReadFile("/proc/self/status")
	var rss []string
	for _, ln := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(ln, "VmRSS:") || strings.HasPrefix(ln, "VmHWM:") {
			rss = append(rss, ln)
		}
	}
	var timings []time.Duration
	for i := 0; i < 10; i++ {
		start := time.Now()
		p, e := h.page("", "", "", "", 100, nil)
		if e != nil || len(p["events"].([]Event)) != 100 {
			t.Fatal("invalid page")
		}
		timings = append(timings, time.Since(start))
	}
	sort.Slice(timings, func(i, j int) bool { return timings[i] < timings[j] })
	count := 0
	cursor := ""
	start := time.Now()
	for {
		r, e := h.page("", "", "", cursor, 1000, nil)
		if e != nil {
			t.Fatal(e)
		}
		count += len(r["events"].([]Event))
		next := r["nextCursor"].(string)
		if next == "" {
			break
		}
		if next == cursor {
			t.Fatal("cursor stalled")
		}
		cursor = next
	}
	t.Logf("originalBytes=%d activeJournalBytes=%d migrationOrFirstOpen=%s reopen=%s heapAfterGC=%d bytes %v page100P50=%s max=%s count=%d fullPagination=%s", n, physical, migration, startup, ms.HeapAlloc, rss, timings[5], timings[9], count, time.Since(start))
}

func TestLocalAggregateBenchmark(t *testing.T) {
	path := os.Getenv("ZASHBOARD_RECORDER_BENCHMARK_JOURNAL")
	if path == "" {
		t.Skip("optional local fixture")
	}
	src, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer src.Close()
	first, e := bufio.NewReader(src).ReadBytes('\n')
	if e != nil {
		t.Fatal(e)
	}
	var row1 row
	if e = json.Unmarshal(first, &row1); e != nil {
		t.Fatal(e)
	}
	if _, e = src.Seek(0, io.SeekStart); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	dst, e := os.Create(filepath.Join(dir, row1.Backend+".jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.Copy(dst, src); e != nil {
		t.Fatal(e)
	}
	dst.Close()
	h, e := openHistory(dir, Backend{ID: row1.Backend}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	from, to := "", ""
	for _, g := range h.frameGroups() {
		if from == "" || g.meta.Min < from {
			from = g.meta.Min
		}
		if g.meta.Max > to {
			to = g.meta.Max
		}
	}
	begin := time.Now()
	result := h.aggregate(from, to, nil, 30)
	elapsed := time.Since(begin)
	if result["storageError"] == true {
		t.Fatal("aggregate failed")
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	status, _ := os.ReadFile("/proc/self/status")
	var rss []string
	for _, ln := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(ln, "VmRSS:") || strings.HasPrefix(ln, "VmHWM:") {
			rss = append(rss, ln)
		}
	}
	t.Logf("samples=%v labeledRoutes=%d omitted=%v elapsed=%s heapAfterGC=%d %v", result["samples"], len(result["routes"].([]*routeBucket)), result["omittedByQueryLimit"], elapsed, ms.HeapAlloc, rss)
}

// Optional pressure fixture exercises historical cardinality, not network
// payloads. It intentionally exceeds the small-profile caches and diagnostic
// member limit while retaining raw events within the physical journal budget.
func TestLocalExtremeWorkingSetBenchmark(t *testing.T) {
	if os.Getenv("ZASHBOARD_RECORDER_STRESS") != "1" {
		t.Skip("optional synthetic resource fixture")
	}
	h, e := openHistory(t.TempDir(), Backend{ID: "stress"}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-3 * time.Hour)
	for i := 0; i < 200; i++ {
		ts := timestamp(base.Add(time.Duration(i) * time.Second))
		batch := make([]row, 0, 100)
		for j := 0; j < 100; j++ {
			n := i*100 + j
			label := fmt.Sprintf("historical-%05d", n)
			switch n % 4 {
			case 0:
				v := h.event("operation", ts, ts, "", Data{"operationId": label, "group": "AI", "requested": label, "outcome": "accepted"})
				v.ID = "op:" + label
				batch = append(batch, v)
			case 1:
				batch = append(batch, h.event("provider", ts, ts, "provider:"+label, Data{"provider": label, "present": true, "members": []string{label + "-one", label + "-two"}}))
			default:
				batch = append(batch, h.event("group", ts, ts, "group:"+label, Data{"group": label, "type": "Selector", "members": []string{label + "-one", label + "-two"}, "now": label + "-one"}))
			}
		}
		if e = h.commit(batch, ts); e != nil {
			t.Fatal(e)
		}
	}
	members := make([]string, 9000)
	for i := range members {
		members[i] = fmt.Sprintf("node-%05d", i)
	}
	ts := now()
	if e = h.commit([]row{h.event("coverage", ts, ts, "coverage:providers", Data{"stream": "providers", "state": "ok"}), h.event("provider", ts, ts, "provider:large", Data{"provider": "large", "present": true, "members": members})}, ts); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < len(members); i += 100 {
		var batch []row
		for _, n := range members[i:min(i+100, len(members))] {
			batch = append(batch, h.event("health", ts, ts, n, Data{"provider": "large", "target": "https://fixture.invalid", "node": n, "delayMs": 10, "success": true}))
		}
		if e = h.commit(batch, ts); e != nil {
			t.Fatal(e)
		}
	}
	if len(h.last) > 8194 || len(h.providerNames) > 2048 || h.providerNameBytes > 256<<10 {
		t.Fatal("state cache exceeds contract")
	}
	before := time.Now()
	result := h.diagnose("large", "https://fixture.invalid", now(), 300)
	latency := time.Since(before)
	if result["membershipState"] != "incomplete_query_limit" || result["membersOmittedByQueryLimit"] != 808 {
		t.Fatal("query cap not visible", result["membershipState"], result["membersOmittedByQueryLimit"])
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	status, _ := os.ReadFile("/proc/self/status")
	var rss []string
	for _, ln := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(ln, "VmRSS:") || strings.HasPrefix(ln, "VmHWM:") {
			rss = append(rss, ln)
		}
	}
	t.Logf("activeBytes=%d rows=%d stateRefs=%d providerLabels=%d providerLabelBytes=%d memberCount=%v omitted=%v heapAfterGC=%d diagnosticLatency=%s %v", h.size, h.rowCount, len(h.last), len(h.providerNames), h.providerNameBytes, result["memberCount"], result["membersOmittedByQueryLimit"], ms.HeapAlloc, latency, rss)
}

func TestLocalCompactionPressureBenchmark(t *testing.T) {
	if os.Getenv("ZASHBOARD_RECORDER_STRESS") != "1" {
		t.Skip("optional pressure fixture")
	}
	h, e := openHistory(t.TempDir(), Backend{ID: "pressure-resource"}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	base := time.Now().UTC().Add(-time.Hour)
	compactions := 0
	for i := 0; i < 1000; i++ {
		ts := timestamp(base.Add(time.Duration(i) * time.Second))
		var batch []row
		for j := 0; j < 16; j++ {
			var label strings.Builder
			for k := 0; k < 100; k++ {
				label.WriteString(digest(fmt.Sprintf("%d,%d,%d", i, j, k)))
			}
			id := fmt.Sprintf("conn-%d-%d", i, j)
			batch = append(batch, h.event("connection", ts, ts, "conn:"+id, Data{"connectionId": id, "start": ts, "chains": []string{"JP", "AI"}, "providerChains": []string{"airport", ""}, "processPath": label.String(), "download": i * j, "upload": i}))
		}
		old := h.totalBytes()
		if e = h.commit(batch, ts); e != nil {
			t.Fatal(e)
		}
		if h.totalBytes() < old {
			compactions++
		}
		if h.totalBytes() > 8<<20 {
			t.Fatal("over physical cap")
		}
		if compactions >= 2 {
			break
		}
	}
	if compactions < 2 {
		t.Fatal("did not reach pressure")
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	status, _ := os.ReadFile("/proc/self/status")
	var rss []string
	for _, ln := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(ln, "VmRSS:") || strings.HasPrefix(ln, "VmHWM:") {
			rss = append(rss, ln)
		}
	}
	t.Logf("compactions=%d activeBytes=%d rows=%d stateRefs=%d heapAfterGC=%d %v", compactions, h.size, h.rowCount, len(h.last), ms.HeapAlloc, rss)
}

// Test with an isolated local copy only. Export the migrated bytes and verify
// SHA before removing the disposable original and export, then reopen with
// only the bounded active journal. Nothing under the supplied path is edited.
func TestLocalMigrationSpaceReclaim(t *testing.T) {
	path := os.Getenv("ZASHBOARD_RECORDER_BENCHMARK_JOURNAL")
	if path == "" {
		t.Skip("optional local fixture")
	}
	src, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer src.Close()
	line, e := bufio.NewReader(src).ReadBytes('\n')
	if e != nil {
		t.Fatal(e)
	}
	var first row
	if e = json.Unmarshal(line, &first); e != nil {
		t.Fatal(e)
	}
	if _, e = src.Seek(0, io.SeekStart); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	b := Backend{ID: first.Backend}
	legacy := filepath.Join(dir, b.ID+".jsonl")
	f, e := os.Create(legacy)
	if e != nil {
		t.Fatal(e)
	}
	n, e := io.Copy(f, src)
	if e != nil {
		t.Fatal(e)
	}
	f.Close()
	expected, e := fileSHA(legacy)
	if e != nil {
		t.Fatal(e)
	}
	h, e := openHistory(dir, b, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	count := h.rowCount
	total := func() int64 {
		var n int64
		_ = filepath.WalkDir(dir, func(_ string, entry os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if entry.Type().IsRegular() {
				st, e := entry.Info()
				if e != nil {
					return e
				}
				n += st.Size()
			}
			return nil
		})
		return n
	}
	migratedTotal := total()
	output := filepath.Join(dir, "rollback-export.jsonl")
	if e = exportLegacyJournal(dir, b, output); e != nil {
		t.Fatal(e)
	}
	got, e := fileSHA(output)
	if e != nil || got != expected {
		t.Fatal("rollback export differs", e)
	}
	withExport := total()
	// Both paths were created inside this test's private temporary fixture.
	if e = os.Remove(legacy); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(output); e != nil {
		t.Fatal(e)
	}
	reclaimedTotal := total()
	h, e = openHistory(dir, b, 8<<20)
	if e != nil || h.rowCount != count {
		t.Fatal("active journal after isolated rollback-copy cleanup", e)
	}
	if reclaimedTotal > 8<<20 || migratedTotal-reclaimedTotal != n {
		t.Fatal("space accounting mismatch")
	}
	t.Logf("originalBytes=%d migratedWithLegacy=%d temporarilyWithVerifiedExport=%d afterRetiringDisposableCopies=%d activeRows=%d reclaimedLegacyBytes=%d", n, migratedTotal, withExport, reclaimedTotal, count, n)
}

// An optional exact-history comparison on a private original ZRJ3 file.
// The source is held open and only its complete captured prefix is copied
// into the test directory. Compaction of legacy segments here models
// steady-state newly sealed history; production never rewrites that archive.
func TestLocalSealedCodecBenchmark(t *testing.T) {
	path := os.Getenv("ZASHBOARD_RECORDER_BENCHMARK_ZRJ")
	if path == "" {
		t.Skip("optional local ZRJ benchmark")
	}
	src, e := os.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer src.Close()
	id := strings.TrimSuffix(filepath.Base(path), ".journal")
	b := Backend{ID: id}
	frames, end, e := scanFrames(src, id, true, nil)
	if e != nil || len(frames) == 0 {
		t.Fatal("source scan", e)
	}
	dir := t.TempDir()
	dst, e := os.Create(filepath.Join(dir, id+".journal"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.Copy(dst, io.NewSectionReader(src, 0, end)); e != nil {
		t.Fatal(e)
	}
	dst.Close()
	src.Close()
	budget := int64(256 << 20)
	if end >= budget/2 {
		t.Fatal("fixture exceeds comparison budget")
	}
	h, e := openHistory(dir, b, budget)
	if e != nil {
		t.Fatal(e)
	}
	first, last := "", ""
	for _, m := range h.segments {
		if first == "" || m.Min < first {
			first = m.Min
		}
		last = max(last, m.Max)
	}
	// An exact export hash avoids materializing a large uncompressed file.
	hash := func(h *history) ([32]byte, int) {
		d := sha256.New()
		count := 0
		r, close, e := h.openReader()
		if e != nil {
			t.Fatal(e)
		}
		defer close()
		e = h.eachFrame(func(journalFrame) bool { return true }, false, func(fm journalFrame) error {
			_, raw, e := readFrameRaw(r, fm.offset, fm.size)
			if e != nil {
				return e
			}
			d.Write(raw)
			count += fm.count
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
		var sum [32]byte
		copy(sum[:], d.Sum(nil))
		return sum, count
	}
	orig, count := hash(h)
	asOf, e := time.Parse(time.RFC3339Nano, last)
	if e != nil {
		t.Fatal(e)
	}
	from := timestamp(asOf.Add(-2 * time.Hour))
	query := func(h *history) (Data, Data, Data) {
		start := time.Now()
		page, e := h.page("", "", "", "", 100, nil)
		if e != nil {
			t.Fatal(e)
		}
		pageElapsed := time.Since(start)
		start = time.Now()
		aggregate := h.aggregate(from, last, nil, 30)
		aggregateElapsed := time.Since(start)
		start = time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		view, release, e := h.snapshot(ctx)
		if e != nil {
			cancel()
			t.Fatal(e)
		}
		scan := &journalScanBudget{ctx: ctx, bytes: 32 << 20, frames: 4096, cacheLimit: min(4<<20, view.budget/8)}
		overview, e := view.overviewSnapshot(asOf, 30, 4096, scan)
		release()
		cancel()
		if e != nil {
			t.Fatal(e)
		}
		overviewElapsed := time.Since(start)
		t.Logf("overview physicalReadBytes=%d physicalReadFrames=%d cacheHits=%d cachePeak=%d", (32<<20)-scan.bytes, 4096-scan.frames, scan.cacheHits, scan.cachePeak)
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		t.Logf("physical=%d archive=%d rows=%d segments=%d page100=%s aggregate2h=%s overview24h=%s heapAfterGC=%d", h.totalBytes(), h.archiveBytes(), h.rowCount, len(h.segments), pageElapsed, aggregateElapsed, overviewElapsed, ms.HeapAlloc)
		return page, aggregate, overview
	}
	beforePage, beforeAggregate, beforeOverview := query(h)
	start := time.Now()
	var maxSeal time.Duration
	var maxHeap uint64
	for _, m := range h.segments {
		path := segmentPath(h.segmentDir(), m.Seq)
		_, fs, e := inspectSegment(path, id, m.Seq, m.Size, true)
		if e != nil {
			t.Fatal(e)
		}
		for i := range fs {
			fs[i].offset -= m.Seq * segmentStride
		}
		candidate := history{path: path, id: id, size: m.Size, budget: budget, frames: fs, legacySHA: h.legacySHA, seq: m.Seq}
		sealStarted := time.Now()
		if e = candidate.compactActive(); e != nil {
			t.Fatal(e)
		}
		if e = writeSegmentIndex(path, describeSegment(m.Seq, candidate.size, m.Legacy, candidate.frames), candidate.frames); e != nil {
			t.Fatal(e)
		}
		maxSeal = max(maxSeal, time.Since(sealStarted))
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		maxHeap = max(maxHeap, ms.HeapAlloc)
	}
	t.Logf("single-pass verified compaction=%s maxSealIncludingIndex=%s maxSealHeap=%d originalPhysicalBytes=%d retainedRows=%d", time.Since(start), maxSeal, maxHeap, end, count)
	start = time.Now()
	h, e = openHistory(dir, b, budget)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("reopen=%s", time.Since(start))
	sum, n := hash(h)
	if sum != orig || n != count {
		t.Fatal("original raw hash/count changed")
	}
	afterPage, afterAggregate, afterOverview := query(h)
	if !bytes.Equal(encoded(beforePage["events"]), encoded(afterPage["events"])) ||
		beforePage["nextCursor"] != afterPage["nextCursor"] || !bytes.Equal(encoded(beforeAggregate), encoded(afterAggregate)) {
		t.Fatal("historical page or aggregate changed")
	}
	// Physical storage is expected to change; the actual observation and
	// coverage results must not.
	beforeCoverage, afterCoverage := beforeOverview["coverage"].(Data), afterOverview["coverage"].(Data)
	t.Logf("overviewQueryLimited before=%v after=%v", beforeCoverage["queryLimited"], afterCoverage["queryLimited"])
	delete(beforeCoverage, "retention")
	delete(afterCoverage, "retention")
	equal := bytes.Equal(encoded(beforeOverview), encoded(afterOverview))
	t.Logf("rawSHAAndCountEqual=true pageAndAggregateEqual=true overviewEqual=%t", equal)
	if !equal {
		t.Fatal("overview observations or coverage changed")
	}
}
