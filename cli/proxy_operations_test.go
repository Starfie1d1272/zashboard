package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func proxyFixture(t *testing.T, handler http.HandlerFunc) *application {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("ZASHBOARD_CONFIG_DIR", isolatedTestState(t))
	a := &application{timeout: 5 * time.Second, receiptConfigPath: func() (string, error) { return "", os.ErrNotExist }}
	r := a.profileCommand([]string{"add", "fixture", "--url", server.URL, "--no-auth"})
	if r.Error != nil {
		t.Fatalf("create fixture profile: %+v", r.Error)
	}
	a.profileID = "fixture"
	return a
}

func fixtureReply(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func TestGroupSelectionVerifiesPinNotTraffic(t *testing.T) {
	var mu sync.Mutex
	var fixed string
	var putCount, deleteCount int
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /group/A%2FB":
			fixtureReply(w, map[string]any{"name": "A/B", "type": "URLTest", "all": []string{"m+1", "m2"}, "fixed": fixed, "now": "m2"})
		case "PUT /proxies/A%2FB":
			var data map[string]string
			if json.NewDecoder(r.Body).Decode(&data) != nil || data["name"] != "m+1" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected select payload: %v", data)
				w.WriteHeader(400)
				return
			}
			putCount++
			// The second write is acknowledged without changing the group.
			if putCount == 1 {
				fixed = data["name"]
			}
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /proxies/A%2FB":
			deleteCount++
			fixed = ""
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unplanned request: %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	selectArgs := []string{"select", "A/B", "m+1"}
	r := a.groupsCommand(ctx, selectArgs)
	if r.State != "verified" || r.Data.(map[string]any)["trafficRouteVerified"] != false {
		t.Fatalf("expected fixed-state verification, not traffic verification: %+v", r)
	}
	if r := a.groupsCommand(ctx, []string{"unpin", "A/B"}); r.State != "verified" {
		t.Fatalf("expected empty fixed member to verify unpin: %+v", r)
	}
	if r := a.groupsCommand(ctx, selectArgs); r.State != "unknown" || r.Error.Code != "readback_mismatch" {
		t.Fatalf("a 204 without a changed pin is not proof: %+v", r)
	}
	if r := a.groupsCommand(ctx, []string{"select", "A/B", "not present"}); r.State != "failed" || r.Error.Code != "member_not_found" {
		t.Fatalf("selection must validate membership before writing: %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if putCount != 2 || deleteCount != 1 {
		t.Fatalf("unexpected selection/unpin count: %d/%d", putCount, deleteCount)
	}
}

func TestGroupProbeNeverCallsAnUnverifiedBuild(t *testing.T) {
	var mu sync.Mutex
	version := "v1.18.0"
	var probes int
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /group/test":
			fixtureReply(w, map[string]any{"name": "test", "type": "Fallback", "all": []string{"online", "offline", "missing"}, "fixed": "offline"})
		case "GET /version":
			fixtureReply(w, map[string]any{"meta": true, "version": version})
		case "GET /group/test/delay":
			probes++
			query := r.URL.Query()
			if query.Get("keep-fixed") != "true" || query.Get("url") != "https://example.invalid/204" || query.Get("timeout") != "3000" || query.Get("expected") != "204" {
				t.Errorf("unexpected or unsafe group probe: %v", query)
			}
			fmt.Fprint(w, `{"online":8,"offline":0}`)
		default:
			t.Errorf("unplanned request: %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	args := []string{"group", "test", "--url", "https://example.invalid/204", "--expected", "204"}
	if r := a.testCommand(ctx, args); r.State != "unsupported" {
		t.Fatalf("unsafe build was not rejected: %+v", r)
	}
	for _, v := range []string{"alpha-399800d", "alpha-smart-15d3fbb", "alpha-399800c"} {
		mu.Lock()
		version = v
		mu.Unlock()
		r := a.testCommand(ctx, args)
		if v == "alpha-399800d" {
			if r.State != "unsupported" {
				t.Fatalf("unverified neighboring Alpha build was not rejected: %+v", r)
			}
			continue
		}
		if r.State != "verified" {
			t.Fatalf("verified build %s did not report its samples: %+v", v, r)
		}
		samples := r.Data.(map[string]any)["samples"].(map[string]probeReading)
		if samples["online"].DelayMS != 8 || samples["offline"].State != "failed" || samples["missing"].State != "unknown" {
			t.Fatalf("could not distinguish success, failure and absent samples: %+v", samples)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if probes != 2 {
		t.Errorf("expected exactly two verified-build probes, got %d", probes)
	}
}

func TestProviderRefreshAndHealthcheckNeedReadback(t *testing.T) {
	var mu sync.Mutex
	var checks, updates int
	stale := time.Now().Add(-5 * time.Minute).UTC()
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /providers/proxies/p":
			const target = "https://example.invalid/204"
			latest := stale
			if checks == 2 {
				latest = time.Now().UTC()
			}
			fixtureReply(w, map[string]any{"name": "p", "type": "Proxy", "testUrl": target, "updatedAt": stale, "proxies": []any{
				map[string]any{"name": "m", "type": "Socks5", "extra": map[string]any{target: map[string]any{
					"history": []proxySample{{Time: latest, Delay: 42}},
				}}},
			}})
		case "GET /providers/proxies/p/healthcheck":
			checks++
			w.WriteHeader(http.StatusNoContent)
		case "GET /providers/rules":
			count := 2
			if updates > 0 {
				count = 3
			}
			fixtureReply(w, map[string]any{"providers": map[string]any{"r": map[string]any{"name": "r", "ruleCount": count, "updatedAt": stale}}})
		case "PUT /providers/rules/r":
			updates++
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unplanned request: %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	if r := a.testCommand(ctx, []string{"provider", "p"}); r.State != "unknown" || r.Error.Code != "sample_missing" {
		t.Fatalf("204 and stale history cannot prove a provider health check: %+v", r)
	}
	r := a.providersCommand(ctx, []string{"proxies", "healthcheck", "p"})
	if r.State != "verified" || r.Data.(map[string]any)["samples"].(map[string]providerReading)["m"].DelayMS != 42 {
		t.Fatalf("expected fresh provider history, got %+v", r)
	}
	if r := a.providersCommand(ctx, []string{"rules", "update", "r"}); r.State != "verified" {
		t.Fatalf("changed rule count should verify observable refresh: %+v", r)
	}
	if r := a.providersCommand(ctx, []string{"rules", "update", "r"}); r.State != "unknown" || r.Error.Code != "refresh_unverified" {
		t.Fatalf("unchanged rule inventory is not proof of refresh: %+v", r)
	}
}

func TestProxyMutationsServerErrorLeavesOutcomeUnknown(t *testing.T) {
	var mu sync.Mutex
	fixed := "old"
	providerCount := 2
	var selectWrites, unpinWrites, providerWrites int
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /group/g":
			fixtureReply(w, map[string]any{"name": "g", "type": "URLTest", "all": []string{"old", "new"}, "fixed": fixed})
		case "PUT /proxies/g":
			selectWrites++
			fixed = "new"
			w.WriteHeader(http.StatusInternalServerError)
		case "DELETE /proxies/g":
			unpinWrites++
			fixed = ""
			w.WriteHeader(http.StatusBadGateway)
		case "GET /providers/rules":
			fixtureReply(w, map[string]any{"providers": map[string]any{"r": map[string]any{"name": "r", "ruleCount": providerCount}}})
		case "PUT /providers/rules/r":
			providerWrites++
			providerCount++
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Errorf("unplanned request: %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	for _, c := range []struct {
		run    func() result
		status int
	}{
		{func() result { return a.groupsCommand(ctx, []string{"select", "g", "new"}) }, http.StatusInternalServerError},
		{func() result { return a.groupsCommand(ctx, []string{"unpin", "g"}) }, http.StatusBadGateway},
		{func() result { return a.providersCommand(ctx, []string{"rules", "update", "r"}) }, http.StatusServiceUnavailable},
	} {
		r := c.run()
		if r.State != "unknown" || r.Error == nil || r.Error.Code != "mutation_unconfirmed" || r.Error.HTTPStatus != c.status {
			t.Fatalf("server error after applied mutation must be unknown: %+v", r)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if selectWrites != 1 || unpinWrites != 1 || providerWrites != 1 || fixed != "" || providerCount != 3 {
		t.Fatalf("unexpected final state or duplicate writes: %d %d %d, fixed=%q, providerCount=%d", selectWrites, unpinWrites, providerWrites, fixed, providerCount)
	}
}

func TestProviderListingClassifiesWithoutFiltering(t *testing.T) {
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/providers/proxies" {
			t.Errorf("unexpected inventory request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
			return
		}
		fixtureReply(w, map[string]any{"providers": map[string]any{
			"Auto":   map[string]any{"name": "Auto", "type": "Proxy", "vehicleType": "Compatible", "proxies": []any{}},
			"Local":  map[string]any{"name": "Local", "type": "Proxy", "vehicleType": "File", "proxies": []any{}},
			"Future": map[string]any{"name": "Future", "type": "Proxy", "vehicleType": "Unrecognized", "proxies": []any{}},
		}})
	})
	r := a.providersCommand(context.Background(), []string{"proxies", "list"})
	if r.State != "verified" {
		t.Fatalf("provider listing failed: %+v", r)
	}
	providers := r.Data.(map[string]any)["providers"].([]providerView)
	if len(providers) != 3 || providers[0].Name != "Auto" || providers[0].Source != "virtual" ||
		providers[1].Name != "Future" || providers[1].Source != "unknown" ||
		providers[2].Name != "Local" || providers[2].Source != "configured" {
		t.Fatalf("provider entries were lost or misclassified: %+v", providers)
	}
}

func TestSmartWeightsNormalizesOnlyEmptyGroupRankings(t *testing.T) {
	var mu sync.Mutex
	body := `{"weights":{"Empty":null,"Cached":[{"Name":"Node","Rank":"S","Weight":8.5}]},"errors":{"Unavailable":"backend error"}}`
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/group/weights" {
			t.Errorf("unexpected weight request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
			return
		}
		fmt.Fprint(w, body)
	})
	r := a.smartWeights(context.Background(), nil)
	if r.State != "verified" {
		t.Fatalf("valid Smart mixed result should be accepted: %+v", r)
	}
	d := r.Data.(map[string]any)
	weights := d["weights"].(map[string][]smartWeight)
	if weights["Empty"] == nil || len(weights["Empty"]) != 0 ||
		len(weights["Cached"]) != 1 || weights["Cached"][0] != (smartWeight{Name: "Node", Rank: "S", Weight: 8.5}) ||
		len(weights) != 2 || len(d["unavailableGroups"].([]string)) != 1 || d["unavailableGroups"].([]string)[0] != "Unavailable" {
		t.Fatalf("empty ranking normalization altered valid values or errors: %+v", d)
	}
	mu.Lock()
	body = `{"weights":{},"errors":{"Unavailable":"backend error"}}`
	mu.Unlock()
	if r := a.smartWeights(context.Background(), nil); r.State != "unknown" || r.Error.Code != "weights_unavailable" {
		t.Fatalf("all unavailable groups must remain unknown: %+v", r)
	}
	mu.Lock()
	body = `{"name":"weights","type":"Selector","all":["DIRECT"]}`
	mu.Unlock()
	if r := a.smartWeights(context.Background(), nil); r.State != "unsupported" {
		t.Fatalf("an official-only policy group named weights is not Smart: %+v", r)
	}
}

func TestSubscriptionMetadataDoesNotInventQuotaOrExpiry(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ptr := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name          string
		info          *subscriptionInfo
		quota, expiry string
		used, left    *int64
	}{
		{"absent", nil, "", "", nil, nil},
		{"empty", &subscriptionInfo{}, "unknown", "unknown", nil, nil},
		{"zero", &subscriptionInfo{ptr(0), ptr(0), ptr(0), ptr(0)}, "unknown", "not-reported-or-no-expiry", ptr(0), nil},
		{"negative", &subscriptionInfo{ptr(-1), ptr(1), ptr(100), ptr(-1)}, "unknown", "unknown", nil, nil},
		{"partial", &subscriptionInfo{Upload: ptr(10), Total: ptr(100), Expire: ptr(now.Unix() + 1)}, "unknown", "active", nil, nil},
		{"available", &subscriptionInfo{ptr(20), ptr(30), ptr(100), ptr(now.Unix() + 1)}, "available", "active", ptr(50), ptr(50)},
		{"exhausted", &subscriptionInfo{ptr(70), ptr(80), ptr(100), ptr(now.Unix())}, "exhausted", "expired", ptr(150), ptr(0)},
		{"overflow", &subscriptionInfo{ptr(math.MaxInt64), ptr(1), ptr(math.MaxInt64), ptr(math.MaxInt64)}, "unknown", "unknown", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := tc.info.view(now)
			if tc.info == nil {
				if v != nil {
					t.Fatal("missing subscription must remain absent")
				}
				return
			}
			if v.QuotaState != tc.quota || v.ExpiryState != tc.expiry || !sameOptionalInteger(v.UsedBytes, tc.used) || !sameOptionalInteger(v.RemainingBytes, tc.left) {
				t.Fatalf("unexpected subscription metadata: %+v", v)
			}
			if (v.ExpiresAt != nil) != oneOf(tc.expiry, "active", "expired") {
				t.Fatal("expiry timestamp must only be present for valid positive dates")
			}
		})
	}
}

func sameOptionalInteger(a, b *int64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func TestTypedProxyProviderMetadataAndSafeMultiTargetHistory(t *testing.T) {
	const safe = "https://example.invalid/204"
	const private1 = "https://private-user:private-pass@example.invalid/204?private-key=one"
	const private2 = "https://example.invalid/204?private-key=two"
	node := map[string]any{
		"name": "node", "type": "Direct", "udp": false, "xudp": true, "uot": false, "tfo": true,
		"mptcp": false, "smux": false, "routing-mark": 0, "interface": "", "dialer-proxy": "",
		"testUrl": private1, "icon": "", "selectable": false, "unrecognizedSecret": "never-return-raw",
		"extra": map[string]any{
			safe:     map[string]any{"alive": false, "history": []any{}},
			private1: map[string]any{"alive": true, "history": []any{map[string]any{"time": "2026-12-29T00:00:00Z", "delay": 15}}},
			private2: map[string]any{"alive": false, "history": []any{}},
		},
	}
	group := map[string]any{"name": "group", "type": "Smart", "all": []string{"node"}, "now": "node", "testUrl": safe,
		"hidden": false, "expectedStatus": "204", "emptyFallback": "DIRECT", "policy-priority": "node:1.00", "useLightGBM": false,
		"collectData": true, "sampleRate": 0.25, "preferASN": false, "tolerance": 0, "extra": map[string]any{}}
	provider := map[string]any{"name": "p", "type": "Proxy", "vehicleType": "HTTP", "proxies": []any{node},
		"testUrl": private2, "expectedStatus": "204", "subscriptionInfo": map[string]any{"Upload": 0, "Download": 40, "Total": 100, "Expire": -1}}
	plain := map[string]any{"name": "plain", "type": "Proxy", "vehicleType": "File", "proxies": []any{}}
	forkNode := map[string]any{"name": "z-fork", "type": "Direct", "udp": "unexpected", "history": []any{}}
	forkProvider := map[string]any{"name": "z-fork", "type": "Proxy", "vehicleType": "HTTP", "proxies": []any{forkNode},
		"testUrl": safe, "subscriptionInfo": map[string]any{"Upload": "unexpected"}}
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write: %s", r.Method)
			w.WriteHeader(500)
			return
		}
		switch r.URL.Path {
		case "/proxies":
			fixtureReply(w, map[string]any{"proxies": map[string]any{"node": node, "group": group, "z-fork": forkNode}})
		case "/proxies/node", "/providers/proxies/p/node":
			fixtureReply(w, node)
		case "/group":
			fixtureReply(w, map[string]any{"proxies": []any{group}})
		case "/group/group":
			fixtureReply(w, group)
		case "/providers/proxies":
			fixtureReply(w, map[string]any{"providers": map[string]any{"p": provider, "plain": plain, "z-fork": forkProvider}})
		case "/providers/proxies/p":
			fixtureReply(w, provider)
		default:
			t.Errorf("unplanned route: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	})
	ctx := context.Background()
	toJSON := func(r result) map[string]any {
		t.Helper()
		if r.State != "verified" {
			t.Fatalf("unexpected result state: %+v", r.Error)
		}
		b, e := json.Marshal(r.Data)
		if e != nil {
			t.Fatal(e)
		}
		for _, secret := range []string{"private-user", "private-pass", "private-key", "never-return-raw"} {
			if strings.Contains(string(b), secret) {
				t.Fatal("private or unknown field escaped projection")
			}
		}
		var d map[string]any
		if e = json.Unmarshal(b, &d); e != nil {
			t.Fatal(e)
		}
		return d
	}
	checkNode := func(d map[string]any) {
		t.Helper()
		if d["udp"] != false || d["xudp"] != true || d["tfo"] != true || d["mptcp"] != false || d["routing-mark"] != float64(0) || d["dialer-proxy"] != "" || d["testUrl"] != "[redacted]" || d["selectable"] != false {
			t.Fatal("node metadata lost explicit false/zero or safe URL projection")
		}
		extra := d["extra"].(map[string]any)
		if len(extra) != 3 || extra[safe].(map[string]any)["alive"] != false || extra["[redacted-target-1]"] == nil || extra["[redacted-target-2]"] == nil {
			t.Fatal("multi-target histories were dropped, merged or leaked")
		}
		if _, ok := d["hidden"]; ok {
			t.Fatal("absent option was invented")
		}
	}
	checkNode(toJSON(a.nodesCommand(ctx, []string{"show", "node"})))
	listNodes := toJSON(a.nodesCommand(ctx, []string{"list"}))["nodes"].([]any)
	checkNode(listNodes[0].(map[string]any))
	fallback := listNodes[1].(map[string]any)
	if fallback["metadataIncomplete"] != true || fallback["name"] != "z-fork" || fallback["udp"] != nil {
		t.Fatal("malformed optional metadata must not prevent reading core inventory or invent values")
	}
	checkNode(toJSON(a.providersCommand(ctx, []string{"proxies", "show", "p", "node"}))["node"].(map[string]any))
	pv := toJSON(a.providersCommand(ctx, []string{"proxies", "show", "p"}))
	checkNode(pv["nodes"].([]any)[0].(map[string]any))
	for _, p := range []map[string]any{pv, toJSON(a.providersCommand(ctx, []string{"proxies", "list"}))["providers"].([]any)[0].(map[string]any)} {
		sub := p["subscriptionInfo"].(map[string]any)
		if p["testUrl"] != "[redacted]" || p["expectedStatus"] != "204" || sub["Upload"] != float64(0) || sub["usedBytes"] != float64(40) || sub["remainingBytes"] != float64(60) || sub["Expire"] != float64(-1) || sub["expiryState"] != "unknown" {
			t.Fatal("provider list/detail metadata mismatched")
		}
	}
	for _, g := range []map[string]any{toJSON(a.groupsCommand(ctx, []string{"show", "group"})), toJSON(a.groupsCommand(ctx, []string{"list"}))["groups"].([]any)[0].(map[string]any)} {
		if g["hidden"] != false || g["sampleRate"] != 0.25 || g["tolerance"] != float64(0) || g["useLightGBM"] != false || g["testUrl"] != safe || len(g["extra"].(map[string]any)) != 0 {
			t.Fatal("group metadata lost Smart properties or empty extra inventory")
		}
	}
	pList := toJSON(a.providersCommand(ctx, []string{"proxies", "list"}))["providers"].([]any)
	if _, present := pList[1].(map[string]any)["subscriptionInfo"]; present {
		t.Fatal("file provider invented subscription information")
	}
	f := pList[2].(map[string]any)
	if f["metadataIncomplete"] != true || f["testUrl"] != safe || f["memberCount"] != float64(1) || f["subscriptionInfo"] != nil {
		t.Fatal("malformed optional subscription must not prevent core provider inventory")
	}
}
