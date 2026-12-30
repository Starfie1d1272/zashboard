package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func routeFixtureManifest() routeManifest {
	provider := "P"
	id := "p-" + routeDigest([]byte(provider))[:16] + "-1"
	return routeManifest{SchemaVersion: 1, Device: "fixture", Controller: "http://127.0.0.1:12345", RenderedConfigSHA256: strings.Repeat("a", 64), Slots: []routeSlot{
		{ID: "static-1", Group: "zashboard-route-static-1", RuleProvider: "zashboard-route-static-1", File: "slots/static-1.yaml", StaticNodes: []string{"DIRECT", "node-b"}},
		{ID: id, Provider: &provider, Group: "zashboard-route-" + id, RuleProvider: "zashboard-route-" + id, File: "slots/" + id + ".yaml"},
	}}
}
func fixtureRequest(m routeManifest, id, op, domain, match string, target *routeTarget) routeRequest {
	return routeRequest{SchemaVersion: 1, RequestID: strings.Repeat(id, 32), Device: m.Device, Operation: op, Domain: domain, Match: match, Target: target}
}
func TestRouteLeaseContract(t *testing.T) {
	m := routeFixtureManifest()
	if e := m.validate(false); e != nil {
		t.Fatal(e)
	}
	bad := m
	bad.Controller = "http://127.0.0.1.example.com:9090"
	if bad.validate(false) == nil {
		t.Fatal("remote controller accepted")
	}
	for _, domain := range []string{"127.0.0.1", "x.local", "some.home.arpa", "https://example.com", "bad,name.com", "-bad.example.com", "example.com\n"} {
		if _, e := routeDomain(domain); e == nil {
			t.Fatalf("accepted unsafe domain %q", domain)
		}
	}
	if got, e := routeDomain("A.Example.COM."); e != nil || got != "a.example.com" {
		t.Fatalf("canonical DNS %q %v", got, e)
	}
	now := time.Now().UTC()
	target := routeTarget{Node: "node-b"}
	req := fixtureRequest(m, "a", "add", "a.example.com", "suffix", &target)
	expires := now.Add(time.Hour)
	req.ExpiresAt = &expires
	b, _ := json.Marshal(req)
	if _, e := parseRouteRequest(b, m.Device, req.RequestID, now); e != nil {
		t.Fatal(e)
	}
	dup := append([]byte(`{"operation":"remove",`), b[1:]...)
	if _, e := parseRouteRequest(dup, m.Device, req.RequestID, now); e == nil {
		t.Fatal("duplicate JSON key accepted")
	}
	s := newRouteState(m.Device)
	lease, e := s.plan(m, req)
	if e != nil || lease.Slot != "static-1" {
		t.Fatalf("plan %v %v", lease, e)
	}
	s.Pending = nil
	provider := "P"
	other := routeTarget{Provider: &provider, Node: "provider-b"}
	overlap := fixtureRequest(m, "b", "add", "x.a.example.com", "exact", &other)
	if _, e = s.plan(m, overlap); e == nil || e.Code != "route_overlap" {
		t.Fatalf("overlap accepted: %v", e)
	}
	stale := uint64(0)
	overlap.ExpectedGeneration = &stale
	if _, e = s.plan(m, overlap); e == nil || e.Code != "route_generation_changed" {
		t.Fatal("stale generation accepted")
	}
	if string(routePayload(s.Leases)) != "payload:\n  - 'DOMAIN-SUFFIX,a.example.com'\n" {
		t.Fatalf("wrong payload %s", routePayload(s.Leases))
	}
	if !s.expire(expires) || len(s.Leases) != 0 || string(routePayload(s.Leases)) != "payload: []\n" {
		t.Fatal("expiry did not clear desired route")
	}
}

type routeTestFiles struct {
	root   string
	states []routeState
}

func (f *routeTestFiles) readSlot(s routeSlot) ([]byte, error) {
	return os.ReadFile(filepath.Join(f.root, filepath.FromSlash(s.File)))
}
func (f *routeTestFiles) writeSlot(s routeSlot, b []byte) error {
	path := filepath.Join(f.root, filepath.FromSlash(s.File))
	if e := os.WriteFile(path+".new", b, 0600); e != nil {
		return e
	}
	return os.Rename(path+".new", path)
}
func (f *routeTestFiles) saveState(s routeState) error {
	b, _ := json.Marshal(s)
	var copy routeState
	_ = json.Unmarshal(b, &copy)
	f.states = append(f.states, copy)
	return nil
}
func routeFixtureFiles(t *testing.T, m routeManifest) *routeTestFiles {
	t.Helper()
	root := t.TempDir()
	if e := os.Mkdir(filepath.Join(root, "slots"), 0700); e != nil {
		t.Fatal(e)
	}
	f := &routeTestFiles{root: root}
	for _, s := range m.Slots {
		if e := f.writeSlot(s, routePayload(nil)); e != nil {
			t.Fatal(e)
		}
	}
	return f
}

type routeFakeController struct {
	files               routeEngineFiles
	groups              map[string]routeGroupState
	providers           map[string]routeRuleState
	calls               []string
	failNextPublishRead bool
	pendingReadFailure  bool
}

func (c *routeFakeController) verifyLayout(context.Context, routeManifest) *commandError { return nil }
func (c *routeFakeController) group(_ context.Context, s routeSlot) (routeGroupState, *commandError) {
	return c.groups[s.ID], nil
}
func (c *routeFakeController) rules(_ context.Context, s routeSlot) (routeRuleState, *commandError) {
	if c.pendingReadFailure {
		c.pendingReadFailure = false
		return routeRuleState{}, unknown("transport", "fixture read unavailable")
	}
	return c.providers[s.ID], nil
}
func (c *routeFakeController) targetAvailable(_ context.Context, _ routeSlot, t routeTarget, g routeGroupState) *commandError {
	if !slices.Contains(g.Members, t.Node) {
		return failure("route_node_unavailable", "fixture missing node")
	}
	return nil
}
func (c *routeFakeController) selectNode(_ context.Context, s routeSlot, node string) *commandError {
	c.calls = append(c.calls, "select:"+s.ID)
	if c.providers[s.ID].Count != 0 {
		return failure("unsafe_select", "fixture provider was not emptied")
	}
	g := c.groups[s.ID]
	g.Now = node
	c.groups[s.ID] = g
	return unknown("mutation_unconfirmed", "fixture applied then HTTP 500")
}
func (c *routeFakeController) updateRules(_ context.Context, s routeSlot) *commandError {
	b, e := c.files.readSlot(s)
	if e != nil {
		return failure("file", "fixture file absent")
	}
	n := bytes.Count(b, []byte("\n  - "))
	now := time.Now().UTC()
	c.providers[s.ID] = routeRuleState{n, &now}
	c.calls = append(c.calls, fmt.Sprintf("rules:%s:%d", s.ID, n))
	if n > 0 && c.failNextPublishRead {
		c.failNextPublishRead = false
		c.pendingReadFailure = true
	}
	return unknown("mutation_unconfirmed", "fixture applied then HTTP 500")
}
func TestRouteEngineRecoveryDoesNotReplayAppliedMutation(t *testing.T) {
	m := routeFixtureManifest()
	files := routeFixtureFiles(t, m)
	ctrl := &routeFakeController{files: files, groups: map[string]routeGroupState{}, providers: map[string]routeRuleState{}, failNextPublishRead: true}
	for _, slot := range m.Slots {
		members := []string{"REJECT", "DIRECT", "node-b"}
		if slot.Provider != nil {
			members = []string{"REJECT", "provider-b"}
		}
		ctrl.groups[slot.ID] = routeGroupState{"REJECT", members}
		ctrl.providers[slot.ID] = routeRuleState{}
	}
	s := newRouteState(m.Device)
	target := routeTarget{Node: "node-b"}
	if _, e := s.plan(m, fixtureRequest(m, "a", "add", "route-fixture.invalid", "exact", &target)); e != nil {
		t.Fatal(e)
	}
	engine := routeEngine{files, ctrl}
	if e := engine.reconcile(context.Background(), &s, m); e == nil || e.Code != "route_provider_unconfirmed" {
		t.Fatalf("wanted unknown after applied response and failed read: %v", e)
	}
	if got := s.Observed["static-1"]; got.State != "pending" || got.Phase != "publish" || got.RuleCount == nil || *got.RuleCount != 0 {
		t.Fatalf("no persisted recovery intent: %+v", got)
	}
	calls := len(ctrl.calls)
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e)
	}
	if len(ctrl.calls) != calls || s.Observed["static-1"].State != "verified" {
		t.Fatalf("replayed mutation or unverified %+v", ctrl.calls)
	}
	s.Pending = nil
	// Cross-slot replacement first clears the old rule. Its unknown HTTP
	// result is harmless only because count readback confirms zero.
	other := routeTarget{Provider: m.Slots[1].Provider, Node: "provider-b"}
	r := fixtureRequest(m, "b", "add", "route-fixture.invalid", "exact", &other)
	r.Replace = true
	if _, e := s.plan(m, r); e != nil {
		t.Fatal(e)
	}
	before := len(ctrl.calls)
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e)
	}
	if got := ctrl.calls[before:]; len(got) != 3 || got[0] != "rules:static-1:0" || got[1] != "select:"+m.Slots[1].ID || got[2] != "rules:"+m.Slots[1].ID+":1" {
		t.Fatalf("unsafe order %v", got)
	}
	// Provider node disappears; leave the rule empty rather than using
	// an unrequested selector fallback.
	ctrl.groups[m.Slots[1].ID] = routeGroupState{"REJECT", []string{"REJECT"}}
	if e := engine.reconcile(context.Background(), &s, m); e == nil || ctrl.providers[m.Slots[1].ID].Count != 0 {
		t.Fatalf("missing node did not fail closed: %v", e)
	}
}

func fixturePort(t *testing.T) int {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
func fixtureHTTPProxy(label string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			j, ok := w.(http.Hijacker)
			if !ok {
				return
			}
			conn, rw, e := j.Hijack()
			if e != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
			_ = rw.Flush()
			q, e := http.ReadRequest(rw.Reader)
			if e != nil {
				return
			}
			_ = q.Body.Close()
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(label), label)
			_ = rw.Flush()
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(label)))
		_, _ = io.WriteString(w, label)
	}))
}

// Explicitly opt in with a verified installed official/Smart binary. This test
// never accesses a real Controller or subscription; all target/proxy servers
// and ports are loopback, and the config does not enable DNS, TUN, or providers
// that access the network.
func TestRouteLiveOfficial(t *testing.T) {
	binary := os.Getenv("ZASHBOARD_ROUTE_TEST_MIHOMO")
	if binary == "" {
		t.Skip("set ZASHBOARD_ROUTE_TEST_MIHOMO to a verified official binary")
	}
	m := routeFixtureManifest()
	home := t.TempDir()
	files := &routeTestFiles{root: filepath.Join(home, "route-overrides")}
	if e := os.MkdirAll(filepath.Join(files.root, "slots"), 0700); e != nil {
		t.Fatal(e)
	}
	for _, slot := range m.Slots {
		if e := files.writeSlot(slot, routePayload(nil)); e != nil {
			t.Fatal(e)
		}
	}
	a, b := fixtureHTTPProxy("baseline"), fixtureHTTPProxy("override")
	defer a.Close()
	defer b.Close()
	port := func(s *httptest.Server) int { return s.Listener.Addr().(*net.TCPAddr).Port }
	controllerPort, mixedPort := fixturePort(t), fixturePort(t)
	m.Controller = fmt.Sprintf("http://127.0.0.1:%d", controllerPort)
	proxy := func(name string, p int) map[string]any {
		return map[string]any{"name": name, "type": "http", "server": "127.0.0.1", "port": p}
	}
	write := func(name string, value any) {
		data, _ := json.Marshal(value)
		if e := os.WriteFile(filepath.Join(home, name), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("provider.yaml", map[string]any{"proxies": []any{proxy("provider-b", port(b))}})
	write("private.yaml", map[string]any{"payload": []string{}})
	write("private-ip.yaml", map[string]any{"payload": []string{}})
	ruleProviders := map[string]any{
		"private":    map[string]any{"type": "file", "behavior": "domain", "format": "yaml", "path": "./private.yaml"},
		"private-ip": map[string]any{"type": "file", "behavior": "ipcidr", "format": "yaml", "path": "./private-ip.yaml"},
	}
	groups := []any{}
	rules := []string{"RULE-SET,private,DIRECT", "RULE-SET,private-ip,DIRECT,no-resolve"}
	for _, slot := range m.Slots {
		g := map[string]any{"name": slot.Group, "type": "select", "hidden": true, "empty-fallback": "REJECT"}
		if slot.Provider == nil {
			g["proxies"] = append([]string{"REJECT"}, slot.StaticNodes...)
		} else {
			g["proxies"] = []string{"REJECT"}
			g["use"] = []string{*slot.Provider}
		}
		groups = append(groups, g)
		ruleProviders[slot.RuleProvider] = map[string]any{"type": "file", "behavior": "classical", "format": "yaml", "path": "./route-overrides/" + slot.File}
		rules = append(rules, "RULE-SET,"+slot.RuleProvider+","+slot.Group)
	}
	rules = append(rules, "MATCH,node-a")
	write("config.yaml", map[string]any{"mode": "rule", "log-level": "error", "allow-lan": false, "mixed-port": mixedPort, "external-controller": strings.TrimPrefix(m.Controller, "http://"), "profile": map[string]any{"store-selected": true}, "proxies": []any{proxy("node-a", port(a)), proxy("node-b", port(b))}, "proxy-providers": map[string]any{"P": map[string]any{"type": "file", "path": "./provider.yaml", "health-check": map[string]any{"enable": false}}}, "proxy-groups": groups, "rule-providers": ruleProviders, "rules": rules})
	client, e := newController(profile{ID: m.Device, Transport: "http", Endpoint: m.Controller}, 2*time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer client.http.CloseIdleConnections()
	start := func() *exec.Cmd {
		cmd := exec.Command(binary, "-d", home)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if e := cmd.Start(); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			if cmd.Process != nil && cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		for i := 0; i < 60; i++ {
			var v controllerVersion
			if client.request(context.Background(), http.MethodGet, []string{"version"}, nil, nil, &v) == nil {
				t.Logf("isolated core %s", v.Version)
				return cmd
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("isolated core did not start: %s", out.String())
		return nil
	}
	proc := start()
	stop := func() { _ = proc.Process.Kill(); _ = proc.Wait(); client.http.CloseIdleConnections() }
	fetch := func(domain, want string) {
		p, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", mixedPort))
		tr := &http.Transport{Proxy: http.ProxyURL(p), DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		h := &http.Client{Transport: tr, Timeout: 4 * time.Second}
		res, e := h.Get("http://" + domain + "/")
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		got, _ := io.ReadAll(res.Body)
		if string(got) != want {
			t.Fatalf("%s: got %q want %q", domain, got, want)
		}
	}
	s := newRouteState(m.Device)
	engine := routeEngine{files, &nativeRouteController{client: client}}
	fetch("route-fixture.invalid", "baseline")
	static := routeTarget{Node: "node-b"}
	r := fixtureRequest(m, "a", "add", "route-fixture.invalid", "exact", &static)
	expires := time.Now().Add(time.Hour).UTC()
	r.ExpiresAt = &expires
	if _, e := s.plan(m, r); e != nil {
		t.Fatal(e)
	}
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e.Code, e.Message)
	}
	fetch("route-fixture.invalid", "override")
	fetch("other-fixture.invalid", "baseline")
	s.Pending = nil
	s.expire(expires)
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e.Code, e.Message)
	}
	fetch("route-fixture.invalid", "baseline")
	provider := routeTarget{Provider: m.Slots[1].Provider, Node: "provider-b"}
	if _, e := s.plan(m, fixtureRequest(m, "b", "add", "route-fixture.invalid", "suffix", &provider)); e != nil {
		t.Fatal(e)
	}
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e.Code, e.Message)
	}
	fetch("x.route-fixture.invalid", "override")
	stop()
	if e := engine.offline(&s, m); e != nil {
		t.Fatal(e.Code, e.Message)
	}
	proc = start()
	fetch("x.route-fixture.invalid", "baseline")
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e.Code, e.Message)
	}
	fetch("x.route-fixture.invalid", "override")
	s.Pending = nil
	if _, e := s.plan(m, fixtureRequest(m, "c", "remove", "route-fixture.invalid", "suffix", nil)); e != nil {
		t.Fatal(e)
	}
	if e := engine.reconcile(context.Background(), &s, m); e != nil {
		t.Fatal(e.Code, e.Message)
	}
	fetch("x.route-fixture.invalid", "baseline")
}
