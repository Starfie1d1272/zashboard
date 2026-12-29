package main

import (
	"bufio"
	"encoding/json"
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
	stat, e := os.Stat(h.path)
	if e != nil {
		t.Fatal(e)
	}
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
	t.Logf("originalBytes=%d activeJournalBytes=%d migrationOrFirstOpen=%s reopen=%s heapAfterGC=%d bytes %v page100P50=%s max=%s count=%d fullPagination=%s", n, stat.Size(), migration, startup, ms.HeapAlloc, rss, timings[5], timings[9], count, time.Since(start))
}
