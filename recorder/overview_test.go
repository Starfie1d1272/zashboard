package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOverviewRealProbeWindows(t *testing.T) {
	end := time.Now().UTC().Truncate(time.Second)
	at := func(minutes int) string { return timestamp(end.Add(time.Duration(minutes) * time.Minute)) }
	h, e := openHistory(t.TempDir(), Backend{ID: "overview"}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	var rows []row
	// An older observation fetched late belongs to its original probe window.
	for i := 0; i < 37; i++ {
		n := string(rune('A' + i))
		for _, sample := range []struct{ min, count int }{{-17, 33}, {-12, 18}, {-7, 31}} {
			success := i < sample.count
			delay := 0
			if success {
				delay = 100 + i
			}
			rows = append(rows, h.event("health", at(sample.min), at(sample.min+1), "probe"+n, Data{"provider": "fixture", "node": n, "target": "original", "success": success, "delayMs": delay}))
		}
	}
	// Current: two nodes, distinct targets, repeated samples. No guessed denominator.
	rows = append(rows,
		h.event("health", at(-4), at(-1), "a", Data{"provider": "fixture", "node": "a", "target": "one", "success": true, "delayMs": 500}),
		h.event("health", at(-2), at(-1), "a", Data{"provider": "fixture", "node": "a", "target": "one", "success": false, "delayMs": 0}),
		h.event("health", at(-2), at(-1), "a2", Data{"provider": "fixture", "node": "a", "target": "two", "success": true, "delayMs": 120}),
		h.event("health", at(-1), at(-1), "b", Data{"provider": "other", "node": "b", "target": "one", "success": true, "delayMs": 220}),
		h.event("health", at(-25), at(-1), "late", Data{"provider": "fixture", "node": "c", "target": "old", "success": true, "delayMs": 100}),
	)
	for _, s := range overviewStreams {
		for _, v := range []struct {
			m     int
			state string
		}{{-19, "ok"}, {-3, "unknown"}, {-1, "ok"}} {
			rows = append(rows, h.event("coverage", at(v.m), at(v.m), "coverage:"+s, Data{"stream": s, "state": v.state}))
		}
		h.streams[s] = stream{State: "ok", At: at(0)}
	}
	h.pollAt = at(0)
	if e = h.commit(rows, at(0)); e != nil {
		t.Fatal(e)
	}
	out := h.overview(end, 30)
	trend := out["trend"].([]overviewPoint)
	if len(trend) != 288 {
		t.Fatal(len(trend))
	}
	for _, x := range []struct{ bin, passed, total int }{{284, 33, 37}, {285, 18, 37}, {286, 31, 37}, {287, 2, 3}, {280, 0, 0}, {283, 1, 1}} {
		p := trend[x.bin]
		if p.Passed != x.passed || p.Total != x.total || p.Incomplete {
			t.Fatalf("bin %d %+v", x.bin, p)
		}
	}
	if got := out["medianMs"].(*float64); got == nil || *got != 170 {
		t.Fatal("median mismatch", got)
	}
	if got := out["coverage"].(Data)["recording"]; got != "recovered" {
		t.Fatal(got)
	}
	// No stale results when we have not observed any current samples.
	later := h.overview(end.Add(10*time.Minute), 30)
	if v := later["current"].(overviewPoint); v.Total != 0 {
		t.Fatal(v)
	}
	if later["coverage"].(Data)["recording"] != "gap" {
		t.Fatal(later["coverage"])
	}
	h.oldestDropped = at(-1)
	if v := h.overview(end, 30)["current"].(overviewPoint); !v.Incomplete {
		t.Fatal("lost retention detail not exposed")
	}
	h.storageError = true
	if got := h.overview(end, 30)["coverage"].(Data)["recording"]; got != "storage_error" {
		t.Fatal(got)
	}
}

func TestOverviewBoundedCardinality(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "bounded-overview"}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	end := time.Now().UTC().Truncate(time.Second)
	ts := timestamp(end)
	var rows []row
	for i := 0; i < 8200; i++ {
		n := fmt.Sprint(i)
		rows = append(rows, h.event("health", ts, ts, n, Data{"provider": "fixture", "node": n, "target": "fixed", "success": true, "delayMs": 100}))
	}
	if e = h.commit(rows, ts); e != nil {
		t.Fatal(e)
	}
	got := h.overview(end, 30)["current"].(overviewPoint)
	if got.Total != 8192 || got.Passed != 8192 || !got.Incomplete {
		t.Fatalf("unmarked cardinality loss: %+v", got)
	}
}
func TestOverviewExactTimeConflictIsIncomplete(t *testing.T) {
	h, e := openHistory(t.TempDir(), Backend{ID: "ambiguous-overview"}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	end := time.Now().UTC().Truncate(time.Second)
	ts := timestamp(end)
	rows := []row{
		h.event("health", ts, ts, "same", Data{"node": "n", "success": true, "delayMs": 100}),
		h.event("health", ts, ts, "same", Data{"node": "n", "success": false, "delayMs": 0}),
	}
	if e = h.commit(rows, ts); e != nil {
		t.Fatal(e)
	}
	got := h.overview(end, 30)["current"].(overviewPoint)
	if got.Total != 1 || !got.Incomplete {
		t.Fatalf("time conflict is not complete evidence: %+v", got)
	}
}

func TestOverviewReadAuthorization(t *testing.T) {
	b := Backend{ID: "fixture", Read: "fixture-read-secret", Receipt: "fixture-receipt-secret", Origins: []string{"http://localhost"}}
	h, e := openHistory(t.TempDir(), b, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	s := service{c: Config{Backends: []Backend{b}, Interval: 30}, hist: map[string]*history{b.ID: h}}
	for _, v := range []struct {
		method, token, query string
		code                 int
	}{{"GET", "", "", 401}, {"GET", b.Receipt, "", 401}, {"POST", b.Read, "", 405}, {"GET", b.Read, "?kind=health", 400}, {"GET", b.Read, "", 200}} {
		r := httptest.NewRequest(v.method, "/v1/backends/fixture/overview"+v.query, nil)
		if v.token != "" {
			r.Header.Set("Authorization", "Bearer "+v.token)
		}
		r.Header.Set("Origin", "http://localhost")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != v.code {
			t.Fatalf("%s %d vs %d", v.method, w.Code, v.code)
		}
		if w.Code == 200 {
			var result struct {
				Backend string `json:"backendId"`
				Trend   []overviewPoint
			}
			if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Backend != b.ID || len(result.Trend) != 288 || w.Body.Len() > 60000 {
				t.Fatal("invalid fixed overview")
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "http://localhost" {
				t.Fatal("missing CORS")
			}
		}
	}
}

// Optional real local compressed-history workload. Copy only a stable snapshot;
// never modify the active journal, publish raw records, or emit identifiers.
func TestLocalOverviewBenchmark(t *testing.T) {
	path := os.Getenv("ZASHBOARD_RECORDER_OVERVIEW_JOURNAL")
	if path == "" {
		t.Skip("optional real fixture")
	}
	before, e := os.Stat(path)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	after, e := os.Stat(path)
	if e != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("source changed during snapshot")
	}
	dir := t.TempDir()
	id := strings.TrimSuffix(filepath.Base(path), ".journal")
	if e = os.WriteFile(filepath.Join(dir, id+".journal"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	raw = nil
	h, e := openHistory(dir, Backend{ID: id}, 8<<20)
	if e != nil {
		t.Fatal(e)
	}
	var latest string
	for _, fm := range h.frames {
		if fm.max > latest {
			latest = fm.max
		}
	}
	end, e := time.Parse(time.RFC3339Nano, latest)
	if e != nil {
		t.Fatal(e)
	}
	runtime.GC()
	started := time.Now()
	v := h.overview(end, 30)
	elapsed := time.Since(started)
	result, e := json.Marshal(v)
	if e != nil || len(result) > 60000 {
		t.Fatal("unbounded result")
	}
	var observed int
	for _, p := range v["trend"].([]overviewPoint) {
		observed += p.Total
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	status, _ := os.ReadFile("/proc/self/status")
	var rss []string
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmRSS:") || strings.HasPrefix(line, "VmHWM:") {
			rss = append(rss, line)
		}
	}
	t.Logf("rows=%d activeBytes=%d distinctWindowObservations=%d responseBytes=%d latency=%s heapAfterGC=%d %v", h.rowCount, h.size, observed, len(result), elapsed, ms.HeapAlloc, rss)
}
