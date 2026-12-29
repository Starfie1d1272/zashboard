package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func batchItems(t *testing.T, r result) []batchItem {
	t.Helper()
	d, ok := r.Data.(map[string]any)
	if !ok {
		t.Fatalf("missing batch data: %+v", r.Error)
	}
	return d["items"].([]batchItem)
}

func TestProviderBatchExplicitScopeReadbackAndNoReplay(t *testing.T) {
	var mu sync.Mutex
	updates := map[string]int{}
	active, peak, reads := 0, 0, 0
	before := time.Now().Add(-time.Hour).UTC()
	pItem := func(name, kind string) map[string]any {
		data := map[string]any{"name": name, "vehicleType": kind, "updatedAt": before, "proxies": []any{}, "ruleCount": 1}
		if updates[name] > 0 {
			data["updatedAt"] = before.Add(time.Minute)
			data["ruleCount"] = 2
		}
		return data
	}
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path := r.URL.Path
		if r.Method == http.MethodGet {
			reads++
			switch path {
			case "/providers/proxies":
				fixtureReply(w, map[string]any{"providers": map[string]any{"p1": pItem("p1", "HTTP"), "p2": pItem("p2", "File"), "p3": pItem("p3", "Inline"), "default": pItem("default", "Compatible"), "virtual": pItem("virtual", "Compatible")}})
			case "/providers/rules":
				fixtureReply(w, map[string]any{"providers": map[string]any{"r1": pItem("r1", "HTTP"), "r2": pItem("r2", "File")}})
			default:
				if strings.HasPrefix(path, "/providers/proxies/p") {
					name := strings.TrimPrefix(path, "/providers/proxies/")
					fixtureReply(w, pItem(name, "HTTP"))
				} else {
					t.Errorf("unexpected GET %s", path)
					w.WriteHeader(500)
				}
			}
			mu.Unlock()
			return
		}
		if r.Method != http.MethodPut || !(strings.HasPrefix(path, "/providers/proxies/p") || strings.HasPrefix(path, "/providers/rules/r")) {
			mu.Unlock()
			t.Errorf("unexpected update %s %s", r.Method, path)
			w.WriteHeader(500)
			return
		}
		name := path[strings.LastIndex(path, "/")+1:]
		updates[name]++
		active++
		peak = max(peak, active)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		if name == "p2" {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(204)
		}
	})
	ctx := context.Background()
	if r := a.providersCommand(ctx, []string{"proxies", "update", "p1", "p1"}); r.Error == nil || r.Error.exit != 2 {
		t.Fatal("duplicate names were not rejected")
	}
	if r := a.providersCommand(ctx, []string{"proxies", "update", "--all", "p1"}); r.Error == nil || r.Error.exit != 2 {
		t.Fatal("mixed all/name was not rejected")
	}
	mu.Lock()
	if reads != 0 || len(updates) != 0 {
		t.Fatal("invalid batch reached Controller")
	}
	mu.Unlock()
	r := a.providersCommand(ctx, []string{"proxies", "update", "--all"})
	items := batchItems(t, r)
	if r.State != "partial" || r.Error.exit != 4 || len(items) != 3 || items[0].Name != "p1" || items[0].State != "verified" || items[1].Name != "p2" || items[1].State != "unknown" || items[2].State != "verified" {
		t.Fatalf("wrong per-item mutation outcome: %+v", items)
	}
	if len(r.Data.(map[string]any)["excluded"].([]excludedBatchTarget)) != 2 {
		t.Fatal("default/Compatible providers were not explicitly excluded")
	}
	r = a.providersCommand(ctx, []string{"rules", "update", "r2", "r1"})
	items = batchItems(t, r)
	if r.State != "verified" || len(items) != 2 || items[0].Name != "r2" || items[1].Name != "r1" {
		t.Fatal("explicit rule provider selection/result order changed")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, name := range []string{"p1", "p2", "p3", "r1", "r2"} {
		if updates[name] != 1 {
			t.Fatalf("unexpected update count %s=%d", name, updates[name])
		}
	}
	if len(updates) != 5 || peak > 3 {
		t.Fatal("unexpected extra or unbounded provider updates")
	}
}

func TestProbeBatchScopesDedupAndAccurateFailureStates(t *testing.T) {
	var mu sync.Mutex
	requests := map[string]int{}
	active, peak := 0, 0
	mode := "normal"
	version := "alpha-399800c"
	leaf := func(name string) map[string]any { return map[string]any{"name": name, "type": "Socks5"} }
	group := func(name string, all []string) map[string]any {
		return map[string]any{"name": name, "type": "Selector", "all": all, "now": "direct", "fixed": "direct"}
	}
	gA := group("A", []string{"direct", "shared", "reject", "nested", "same", "missing"})
	gB := group("B", []string{"direct", "shared"})
	nested := group("nested", []string{"direct"})
	global := group("GLOBAL", []string{"A"})
	empty := group("empty", []string{})
	gUnknown := map[string]any{"name": "unknown", "type": "Selector"}
	shared := leaf("shared")
	shared["provider-name"] = "p1"
	reject := map[string]any{"name": "reject", "type": "Reject"}
	p1 := map[string]any{"name": "p1", "vehicleType": "HTTP", "proxies": []any{shared, leaf("same"), reject}}
	p2 := map[string]any{"name": "p2", "vehicleType": "File", "proxies": []any{leaf("same")}}
	virtual := map[string]any{"name": "default", "vehicleType": "Compatible", "proxies": []any{leaf("virtual")}}
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path := r.URL.Path
		requests[r.Method+" "+path]++
		m, v := mode, version
		if r.Method != http.MethodGet {
			mu.Unlock()
			t.Errorf("unexpected write %s %s", r.Method, path)
			w.WriteHeader(500)
			return
		}
		probe := strings.HasSuffix(path, "/delay") || strings.HasSuffix(path, "/healthcheck")
		if probe {
			active++
			peak = max(peak, active)
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			mu.Lock()
			active--
			mu.Unlock()
			q := r.URL.Query()
			if q.Get("url") != "https://fixture.invalid/204" || q.Get("timeout") != "3000" || q.Get("expected") != "204" {
				t.Errorf("wrong explicit probe flags")
			}
			if strings.HasPrefix(path, "/group/") {
				if q.Get("keep-fixed") != "true" {
					t.Error("group probe would clear fixed member")
				}
				if path == "/group/B/delay" {
					w.WriteHeader(504)
					fmt.Fprint(w, `{"message":"get delay: all proxies timeout"}`)
					return
				}
				fixtureReply(w, map[string]int{"direct": 20})
				return
			}
			switch m {
			case "official":
				w.WriteHeader(503)
				fmt.Fprint(w, `{"message":"An error occurred in the delay test"}`)
			case "gateway":
				w.WriteHeader(503)
				fmt.Fprint(w, `<html>gateway</html>`)
			case "official-timeout":
				w.WriteHeader(504)
				fmt.Fprint(w, `{"message":"Timeout"}`)
			case "gateway-timeout":
				w.WriteHeader(504)
				fmt.Fprint(w, `{"message":"upstream timed out"}`)
			case "zero":
				fixtureReply(w, map[string]int{"delay": 0})
			case "missing":
				fixtureReply(w, map[string]any{})
			default:
				fixtureReply(w, map[string]int{"delay": 15})
			}
			return
		}
		mu.Unlock()
		switch path {
		case "/proxies":
			fixtureReply(w, map[string]any{"proxies": map[string]any{"direct": leaf("direct"), "shared": shared, "reject": reject, "A": gA, "B": gB, "nested": nested, "GLOBAL": global, "empty": empty, "unknown": gUnknown}})
		case "/providers/proxies":
			fixtureReply(w, map[string]any{"providers": map[string]any{"p1": p1, "p2": p2, "default": virtual}})
		case "/group":
			fixtureReply(w, map[string]any{"proxies": []any{gA, gB, nested, global, empty, gUnknown}})
		case "/group/A":
			fixtureReply(w, gA)
		case "/group/B":
			fixtureReply(w, gB)
		case "/group/nested":
			fixtureReply(w, nested)
		case "/version":
			fixtureReply(w, map[string]any{"meta": true, "version": v})
		case "/providers/proxies/p1":
			fixtureReply(w, p1)
		case "/proxies/direct":
			fixtureReply(w, leaf("direct"))
		case "/providers/proxies/p1/shared":
			fixtureReply(w, shared)
		case "/providers/proxies/p1/same", "/providers/proxies/p2/same":
			fixtureReply(w, leaf("same"))
		default:
			t.Errorf("unplanned request %s", path)
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	opts := []string{"--url", "https://fixture.invalid/204", "--expected", "204"}
	cmd := func(args ...string) result { return a.testCommand(ctx, append(args, opts...)) }
	if r := cmd("nodes", "--all", "direct"); r.Error == nil || r.Error.exit != 2 {
		t.Fatal("mixed --all/name was not rejected")
	}
	mu.Lock()
	if len(requests) != 0 {
		t.Fatal("invalid probe batch reached Controller")
	}
	mu.Unlock()
	r := cmd("group-members", "A", "B")
	items := batchItems(t, r)
	if r.State != "partial" || r.Error.exit != 4 || len(items) != 4 {
		t.Fatalf("unexpected manual group batch %+v", r.Error)
	}
	for _, i := range items {
		if i.Name == "direct" || i.Name == "shared" {
			if i.State != "verified" || !slices.Equal(i.Groups, []string{"A", "B"}) {
				t.Fatal("shared leaf identity/ownership lost")
			}
		}
	}
	mu.Lock()
	if requests["GET /proxies/direct/delay"] != 1 || requests["GET /providers/proxies/p1/shared/healthcheck"] != 1 {
		t.Fatal("duplicate or missing scoped probe")
	}
	mu.Unlock()
	if len(r.Data.(map[string]any)["excluded"].([]excludedBatchTarget)) != 2 {
		t.Fatal("reject/nested were not excluded")
	}
	r = cmd("nodes", "--all")
	items = batchItems(t, r)
	if r.State != "verified" || len(items) != 4 {
		t.Fatalf("all node scoped inventory wrong: %+v", r.Error)
	}
	mu.Lock()
	if requests["GET /providers/proxies/p1/same/healthcheck"] != 1 || requests["GET /providers/proxies/p2/same/healthcheck"] != 1 {
		t.Fatal("same-name different provider scopes were merged")
	}
	mu.Unlock()
	r = cmd("nodes", "same")
	items = batchItems(t, r)
	if r.State != "unknown" || items[0].Started || items[0].Error.Code != "ambiguous_node" {
		t.Fatal("ambiguous unscoped name was probed")
	}
	r = cmd("provider-members", "p1", "--all")
	items = batchItems(t, r)
	if r.State != "verified" || len(items) != 2 {
		t.Fatal("explicit manual provider fallback failed")
	}
	r = cmd("groups", "--all")
	items = batchItems(t, r)
	if r.State != "partial" || r.Error.exit != 4 || len(items) != 4 {
		t.Fatalf("group all did not preserve missing results: %+v", r.Error)
	}
	for _, i := range items {
		if i.Name == "B" {
			if i.State != "unknown" || i.Error.Code != "sample_missing" || i.Data.(map[string]any)["samples"] != nil {
				t.Fatal("whole group timeout fabricated member results")
			}
		}
		if i.Name == "unknown" && i.Started {
			t.Fatal("unknown membership was probed via --all")
		}
	}
	mu.Lock()
	if requests["GET /group/GLOBAL/delay"] != 0 || requests["GET /group/empty/delay"] != 0 || requests["GET /group/unknown/delay"] != 0 || peak > 3 {
		t.Fatal("unexpected group scope or concurrency")
	}
	version = "unverified"
	mu.Unlock()
	r = cmd("groups", "A")
	items = batchItems(t, r)
	if r.State != "unsupported" || items[0].Error.exit != 3 {
		t.Fatal("unverified group build was not blocked")
	}
	for _, tc := range []struct {
		mode, state, sample string
		exit                int
	}{{"official", "failed", "failed", 1}, {"gateway", "unknown", "unknown", 4}, {"official-timeout", "failed", "failed", 1}, {"gateway-timeout", "unknown", "unknown", 4}, {"zero", "failed", "failed", 1}, {"missing", "unknown", "unknown", 4}} {
		mu.Lock()
		mode = tc.mode
		mu.Unlock()
		r = cmd("node", "direct")
		if r.State != tc.state || r.Error.exit != tc.exit || r.Data.(map[string]any)["sample"].(probeReading).State != tc.sample {
			t.Fatalf("single probe misclassified %s: %+v", tc.mode, r)
		}
	}
}

func TestCancelledBatchDoesNotStartUnattemptedItems(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := finishBatch(ctx, "test nodes", "fixture", "explicit", []batchTarget{{Name: "a", Kind: "node"}, {Name: "b", Kind: "node"}}, nil, func(context.Context, batchTarget) result { t.Fatal("cancelled item started"); return result{} })
	if r.State != "unknown" || r.Error.exit != 4 {
		t.Fatal("cancelled batch was falsely reported as failed measurement")
	}
	for _, item := range batchItems(t, r) {
		if item.Started || item.State != "unknown" {
			t.Fatal("unattempted item claimed to have started")
		}
	}
}

func TestGroupAndProviderWithoutAnySuccessfulSample(t *testing.T) {
	const target = "https://fixture.invalid/204"
	var mu sync.Mutex
	complete := false
	var fresh time.Time
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /version":
			fixtureReply(w, map[string]any{"version": "alpha-399800c", "meta": true})
		case "GET /group/g":
			fixtureReply(w, map[string]any{"name": "g", "type": "Selector", "all": []string{"one", "two"}})
		case "GET /group/g/delay":
			d := map[string]int{"one": 0}
			if complete {
				d["two"] = 0
			}
			fixtureReply(w, d)
		case "GET /providers/proxies/p":
			member := func(name string) map[string]any {
				h := []proxySample{}
				if !fresh.IsZero() && (name == "one" || complete) {
					h = append(h, proxySample{Time: fresh, Delay: 0})
				}
				return map[string]any{"name": name, "type": "Socks5", "extra": map[string]any{target: map[string]any{"history": h}}}
			}
			fixtureReply(w, map[string]any{"name": "p", "testUrl": target, "proxies": []any{member("one"), member("two")}})
		case "GET /providers/proxies/p/healthcheck":
			fresh = time.Now().UTC()
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	g := a.testCommand(ctx, []string{"group", "g", "--url", target})
	if g.State != "unknown" || g.Error.Code != "sample_missing" || g.Error.exit != 4 {
		t.Fatal("partial failed+missing group samples must not be verified")
	}
	gs := g.Data.(map[string]any)["samples"].(map[string]probeReading)
	if gs["one"].State != "failed" || gs["two"].State != "unknown" {
		t.Fatal("group evidence was fabricated or lost")
	}
	p := a.testCommand(ctx, []string{"provider", "p"})
	if p.State != "unknown" || p.Error.Code != "sample_missing" {
		t.Fatal("partial failed+missing provider samples must not be verified")
	}
	ps := p.Data.(map[string]any)["samples"].(map[string]providerReading)
	if ps["one"].State != "failed" || ps["two"].State != "unknown" {
		t.Fatal("provider evidence was fabricated or lost")
	}
	mu.Lock()
	complete = true
	mu.Unlock()
	if g = a.testCommand(ctx, []string{"group", "g", "--url", target}); g.State != "failed" || g.Error.Code != "test_failed" {
		t.Fatal("fully failed group samples must remain a measured failure")
	}
	if p = a.testCommand(ctx, []string{"provider", "p"}); p.State != "failed" || p.Error.Code != "test_failed" {
		t.Fatal("fully failed provider samples must remain a measured failure")
	}
}
