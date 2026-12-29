package recorder

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"testing"
	"time"
)

// Explicit benchmark; no production Controller, traffic, or service required.
func BenchmarkFourSyntheticDays(t *testing.B) {
	for i := 0; i < t.N; i++ {
		for _, budget := range []int64{8 << 20, 32 << 20} {
			base := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -4)
			h, e := openHistory(t.TempDir(), Backend{ID: "synth"}, budget)
			if e != nil {
				t.Fatal(e)
			}
			for tick := 0; tick < 4*288; tick++ {
				ts := timestamp(base.Add(time.Duration(tick) * 5 * time.Minute))
				batch := make([]row, 0, 76)
				for i := 0; i < 48; i++ {
					name := fmt.Sprintf("JP-node-%02d", i)
					batch = append(batch, h.event("health", ts, ts, name, Data{"node": name, "provider": "synthetic-airport", "target": "https://fixture.invalid/health", "delayMs": (i + tick) % 91, "success": (i+tick)%91 > 0}))
				}
				for i := 0; i < 24; i++ {
					id := fmt.Sprint(tick, "-", i)
					batch = append(batch, h.event("connection", ts, ts, id, Data{"connectionId": id, "host": "fixture.example", "destinationIP": "192.0.2.10", "destinationPort": "443", "process": "Fixture", "upload": 1150, "download": 4190, "chains": []string{"JP-node-01", "Asia"}}))
				}
				for _, s := range []string{"version", "proxies", "providers", "connections"} {
					batch = append(batch, h.event("coverage", ts, ts, s, Data{"stream": s, "state": "ok"}))
				}
				if e = h.commit(batch, ts); e != nil {
					t.Fatal(e)
				}
				if tick%288 == 287 {
					t.Logf("budgetMiB=%d syntheticDay=%d disk=%d rows=%d droppedThrough=%s", budget>>20, tick/288+1, h.size, h.rowCount, h.oldestDropped)
				}
			}
			runtime.GC()
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			var lat []time.Duration
			for i := 0; i < 50; i++ {
				start := time.Now()
				_, e := h.page("", "", "", "", 1, nil)
				if e != nil {
					t.Fatal(e)
				}
				lat = append(lat, time.Since(start))
			}
			sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
			t.Logf("budgetMiB=%d retained Go heap=%d MiB single-result query p50=%s p98=%s", budget>>20, ms.HeapAlloc>>20, lat[25], lat[49])
			if f, e := os.Stat(h.path); e != nil || f.Size() > budget {
				t.Fatal("over budget")
			}
		}
	}
}
