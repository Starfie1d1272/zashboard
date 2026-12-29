package recorder

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPassiveMultiBackendEndToEnd(t *testing.T) {
	ts := now()
	secret := "explicit-fixture-secret"
	var paths []string
	sim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("unexpected controller request")
		}
		paths = append(paths, r.URL.Path)
		target := "https://name:pass@ai.example/health?mode=model&token=" + secret
		node := Data{"history": []Data{{"time": ts, "delay": 17}}, "name": "region-a", "type": "ss", "extra": Data{target: Data{"history": []Data{{"time": ts, "delay": 17}}}}}
		switch r.URL.Path {
		case "/version":
			json.NewEncoder(w).Encode(Data{"version": "fixture", "secret": secret})
		case "/proxies":
			json.NewEncoder(w).Encode(Data{"proxies": Data{"Auto": Data{"name": "Auto", "type": "Smart", "now": "predicted-not-proof", "all": []string{"region-a"}}, "region-a": node}})
		case "/providers/proxies":
			json.NewEncoder(w).Encode(Data{"providers": Data{"airport": Data{"proxies": []Data{node}, "url": "https://subs.invalid/" + secret}}})
		case "/connections":
			json.NewEncoder(w).Encode(Data{"connections": []Data{{"id": "sample-c", "upload": 12345, "download": 999, "chains": []string{"real-node", "Auto"}, "metadata": Data{"destinationGeoIP": []string{"jp", "asia"}, "specialProxy": Data{"unknown": true}, "host": "chat.example", "destinationIP": "203.0.113.9", "destinationPort": "443", "process": "Browser", "authorization": secret}}}})
		default:
			t.Errorf("unexpected active endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer sim.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			io.WriteString(w, `{"version":"stock"}`)
		case "/proxies":
			io.WriteString(w, `{"proxies":{}}`)
		case "/providers/proxies":
			w.WriteHeader(404)
		default:
			t.Error("unauthorized stream requested")
			w.WriteHeader(403)
		}
	}))
	defer second.Close()
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	origin := "https://dashboard.example"
	b := Backend{ID: "lab", URL: sim.URL, Read: token(), Receipt: token(), Secret: secret, Connections: true, Origins: []string{origin}}
	other := Backend{ID: "other", URL: second.URL, Read: token(), Receipt: token()}
	c := Config{Version: 1, Listen: addr, Collector: "lab-machine", Interval: 30, Budget: 8 << 20, Backends: []Backend{b, other}}
	if e := save(config, c); e != nil {
		t.Fatal(e)
	}
	h, e := openHistory(dir, b, c.Budget)
	if e != nil {
		t.Fatal(e)
	}
	h2, _ := openHistory(dir, other, c.Budget)
	h.poll(context.Background(), b)
	h.poll(context.Background(), b)
	h2.poll(context.Background(), other)
	if len(paths) != 8 {
		t.Fatal(paths)
	}
	if h.storageError {
		t.Fatal("storage")
	}
	h, e = openHistory(dir, b, c.Budget)
	if e != nil {
		t.Fatal(e)
	}
	h.poll(context.Background(), b)
	h2.poll(context.Background(), other)
	s := httptest.NewServer(service{c, config, map[string]*history{"lab": h, "other": h2}})
	defer s.Close()
	call := func(method, path, token, origin, body string) (int, []byte) {
		r, _ := http.NewRequest(method, s.URL+"/v1/backends/"+path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		res, e := s.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, out
	}
	for _, test := range []struct {
		method, p, token, origin string
		want                     int
	}{{"GET", "lab/history", b.Read, origin, 200}, {"GET", "other/history", b.Read, "", 401}, {"GET", "lab/history", b.Receipt, "", 401}, {"GET", "lab/history", b.Secret, "", 401}, {"POST", "lab/operations", b.Read, "", 401}, {"GET", "lab/history", b.Read, "https://alien.example", 403}, {"POST", "lab/capabilities", b.Read, origin, 405}} {
		code, _ := call(test.method, test.p, test.token, test.origin, "")
		if code != test.want {
			t.Errorf("%s %s got %d", test.method, test.p, code)
		}
	}
	_, data := call("GET", "lab/history?kind=health", b.Read, "", "")
	var result struct{ Events []Event }
	if json.Unmarshal(data, &result) != nil || len(result.Events) != 1 || result.Events[0].At != ts || result.Events[0].Data["target"] != "https://ai.example/health?mode=model" {
		t.Fatalf("wrong health %s", data)
	}
	_, data = call("GET", "lab/history?kind=connection", b.Read, "", "")
	if !bytes.Contains(data, []byte("real-node")) || !bytes.Contains(data, []byte(`"destinationGeoIP":["jp","asia"]`)) || !bytes.Contains(data, []byte("203.0.113.9")) || bytes.Contains(data, []byte("predicted-not-proof")) {
		t.Fatal("actual chain missing")
	}
	if e = h.walk(h.frames, func(v row) error {
		raw := encoded(v)
		if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("name:pass")) {
			return fmt.Errorf("credential leak")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if h2.streams["providers"].State != "error" || h2.streams["connections"].State != "disabled" {
		t.Fatal("missing explicit partial coverage")
	}
	op := Data{"id": "op1", "at": ts, "group": "Auto", "requested": "region-a", "outcome": "unknown"}
	for _, outcome := range []string{"unknown", "accepted", "accepted"} {
		op["outcome"] = outcome
		code, data := call("POST", "lab/operations", b.Receipt, origin, string(encoded(op)))
		if code != 200 {
			t.Fatalf("op: %d %s", code, data)
		}
	}
	op["requested"] = "different"
	if code, _ := call("POST", "lab/operations", b.Receipt, origin, string(encoded(op))); code != 409 {
		t.Fatal("conflict allowed")
	}
	_, data = call("GET", "lab/history?kind=operation", b.Read, "", "")
	if e = json.Unmarshal(data, &result); e != nil || len(result.Events) != 1 || result.Events[0].Data["outcome"] != "accepted" {
		t.Fatal("duplicate operation")
	}
	link, e := pairLink(config, c, b, origin, origin+"/ui/", "")
	if e != nil {
		t.Fatal(e)
	}
	u, _ := url.Parse(link)
	decoded, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(u.Fragment, "recorderPair="))
	var pair struct{ Code string }
	_ = json.Unmarshal(decoded, &pair)
	body := string(encoded(Data{"code": pair.Code}))
	if strings.Contains(string(decoded), b.Read) || u.Path != "/ui/" {
		t.Fatal("insecure link")
	}
	if code, _ := call("POST", "lab/pair", "", "https://alien.example", body); code != 403 {
		t.Fatal("cross-origin exchange")
	}
	if code, data := call("POST", "lab/pair", "", origin, body); code != 200 || !bytes.Contains(data, []byte(b.Read)) {
		t.Fatal("grant exchange")
	}
	if code, _ := call("POST", "lab/pair", "", origin, body); code != 410 {
		t.Fatal("grant reused")
	}
}
func TestJournalBudgetAndRetention(t *testing.T) {
	base := time.Now().UTC().AddDate(0, 0, -9)
	h, e := openHistory(t.TempDir(), Backend{ID: "router"}, 65536)
	if e != nil {
		t.Fatal(e)
	}
	for day := 0; day < 10; day++ {
		ts := timestamp(base.Add(time.Duration(day) * 24 * time.Hour))
		var out []row
		for j := 0; j < 250; j++ {
			out = append(out, h.event("health", ts, ts, fmt.Sprint(j), Data{"node": fmt.Sprint(j), "success": j%2 == 0, "delayMs": 35}))
		}
		if e = h.commit(out, ts); e != nil {
			t.Fatal(e)
		}
		st, _ := os.Stat(h.path)
		if st.Size() > 65536 {
			t.Fatalf("size %d", st.Size())
		}
	}
	rows, e := h.page("", "", "summary", "", 100, nil)
	if e != nil || len(rows["events"].([]Event)) == 0 || h.oldestDropped == "" {
		t.Fatalf("missing retention evidence")
	}
	found := false
	if e = h.walk(h.frames, func(v row) error {
		if v.Kind == "summary" && len(encoded(v.Data["healthResults"])) > 10 {
			found = true
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if !found {
		t.Fatal("lost outcome summaries")
	}
	t.Logf("2500 samples, 64KiB hard cap, final journal=%d bytes, retained rows=%d", h.size, h.rowCount)
}
func TestFreshnessDenominatorAndAuthority(t *testing.T) {
	dir := t.TempDir()
	b := Backend{ID: "device", URL: "http://127.0.0.1:9001"}
	h, e := openHistory(dir, b, 65536)
	if e != nil {
		t.Fatal(e)
	}
	b.URL = "http://127.0.0.1:9002"
	if _, e = openHistory(dir, b, 65536); e == nil {
		t.Fatal("cross-device journal was accepted")
	}
	t0 := time.Now().UTC()
	end := timestamp(t0)
	late := timestamp(t0.Add(-15 * time.Minute))
	var rows []row
	rows = append(rows, h.event("coverage", end, end, "coverage:providers", Data{"stream": "providers", "state": "ok"}))
	rows = append(rows, h.event("provider", late, late, "p", Data{"provider": "airport", "members": []string{"a", "b", "c", "d"}}))
	for _, v := range []struct {
		n, target, at string
		pass          bool
	}{{"a", "https://ai.example", end, true}, {"b", "https://ai.example", end, false}, {"c", "https://ai.example", late, false}, {"d", "https://other.example", end, true}} {
		rows = append(rows, h.event("health", v.at, end, v.n, Data{"node": v.n, "provider": "airport", "target": v.target, "success": v.pass}))
	}
	if e = h.commit(rows, end); e != nil {
		t.Fatal(e)
	}
	r := h.diagnose("airport", "https://ai.example", end, 300)
	if r["classification"] != "mixed_test_results" || r["failed"] != 1 || r["passed"] != 1 || len(r["unknown"].([]string)) != 2 {
		t.Fatal(r)
	}
}
func BenchmarkUnchangedPollEvidence(b *testing.B) {
	h, _ := openHistory(b.TempDir(), Backend{ID: "measure"}, 8<<20)
	ts := now()
	var out []row
	for i := 0; i < 200; i++ {
		out = append(out, h.event("health", ts, ts, fmt.Sprint(i), Data{"node": fmt.Sprint(i), "target": "https://example.org/test", "delayMs": 4, "success": true}))
	}
	if e := h.commit(out, ts); e != nil {
		b.Fatal(e)
	}
	b.ReportMetric(float64(h.size), "journal-bytes")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if e := h.commit(out, ts); e != nil {
			b.Fatal(e)
		}
	}
}

func TestLossAndProviderRemovalAreNotNegativeMeasurements(t *testing.T) {
	state := 0
	sampleTime := now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			io.WriteString(w, `{"version":"x"}`)
		case "/proxies":
			io.WriteString(w, `{"proxies":{}}`)
		case "/providers/proxies":
			if state == 1 {
				w.WriteHeader(503)
				return
			}
			if state == 2 {
				io.WriteString(w, `{"providers":{}}`)
				return
			}
			json.NewEncoder(w).Encode(Data{"providers": Data{"A": Data{"proxies": []Data{{"name": "n", "extra": Data{"https://test.invalid": Data{"history": []Data{{"time": sampleTime, "delay": 0}}}}}}}}})
		}
	}))
	defer server.Close()
	b := Backend{ID: "loss", URL: server.URL}
	h, e := openHistory(t.TempDir(), b, 65536)
	if e != nil {
		t.Fatal(e)
	}
	for i, want := range []string{"all_members_failed_this_target", "insufficient_membership_coverage", "provider_removed"} {
		state = i
		h.poll(context.Background(), b)
		res := h.diagnose("A", "https://test.invalid", now(), 300)
		if res["classification"] != want {
			t.Fatal(res)
		}
	}
	ts := now()
	v := h.event("provider", ts, ts, "provider:A", Data{"provider": "A", "members": []string{strings.Repeat("x", 30000)}})
	if e = h.commit([]row{v}, ts); e != nil {
		t.Fatal(e)
	}
	h.storageError = true
	if got := h.diagnose("A", "https://test.invalid", now(), 300); got["classification"] != "insufficient_membership_coverage" || got["storageError"] != true {
		t.Fatal("uncommitted observation confirmed", got)
	}
	h.storageError = false
	if h.streams["journal"].Reason != "record_size_limit" {
		t.Fatal("invisible loss")
	}
	again, e := openHistory(filepath.Dir(h.path), b, 65536)
	if e != nil || again.streams["journal"].Reason != "record_size_limit" {
		t.Fatal("lost loss marker on restart")
	}
	if got := redactString("Authorization: Bearer EXPLICIT_CREDENTIAL", nil); strings.Contains(got, "EXPLICIT_CREDENTIAL") {
		t.Fatal("auth value retained")
	}
	if got := redactString("user@example / Tokyo 192.0.2.2", nil); got != "user@example / Tokyo 192.0.2.2" {
		t.Fatal("ordinary local values lost")
	}
}

func TestManagedPairingGrant(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	origin := "http://127.0.0.1:9090"
	b := Backend{ID: "managed", URL: origin, Read: token(), Receipt: token()}
	c := Config{Version: 1, Listen: addr, Collector: "fixture", Interval: 30, Budget: 8 << 20, Backends: []Backend{b}}
	if e := save(config, c); e != nil {
		t.Fatal(e)
	}
	issue := func(origin, dashboard, alias string, managed bool) (Data, error) {
		flags := []string{"pair", "--config", config, "--id", b.ID, "--origin", origin, "--dashboard", dashboard}
		if managed {
			flags = append(flags, "--managed-link")
		} else {
			flags = append(flags, "--link")
		}
		if alias != "" {
			flags = append(flags, "--controller-alias", alias)
		}
		var out bytes.Buffer
		if e := cmd(flags, &out); e != nil {
			return nil, e
		}
		u, e := url.Parse(strings.TrimSpace(out.String()))
		if e != nil {
			return nil, e
		}
		raw, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(u.Fragment, "recorderPair="))
		if e != nil {
			return nil, e
		}
		var data Data
		e = json.Unmarshal(raw, &data)
		return data, e
	}
	for _, test := range [][3]string{
		{"https://remote.example", "https://remote.example/ui/", ""},
		{origin, "https://remote.example/ui/", ""},
		{origin, origin + "/ui/", "http://127.0.0.1:9091"},
	} {
		if _, e := issue(test[0], test[1], test[2], true); e == nil {
			t.Fatal("improper managed authorization accepted")
		}
	}
	disk, e := readConfig(config)
	if e != nil || len(disk.Backends[0].Origins) != 0 || len(disk.Backends[0].Aliases) != 0 {
		t.Fatal("rejected managed command changed configuration")
	}
	h, e := openHistory(dir, b, c.Budget)
	if e != nil {
		t.Fatal(e)
	}
	s := service{c, config, map[string]*history{b.ID: h}}
	var response Data
	var auth string
	exchange := func(origin string, data Data) int {
		r := httptest.NewRequest("POST", "/v1/backends/managed/pair", bytes.NewReader(encoded(data)))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		response = nil
		_ = json.Unmarshal(w.Body.Bytes(), &response)
		return w.Code
	}
	status := func(requestID string, expected string) {
		var out bytes.Buffer
		e := cmd([]string{"pair-status", "--config", config, "--id", b.ID, "--request-id", requestID}, &out)
		var data Data
		if json.Unmarshal(out.Bytes(), &data) != nil || data["state"] != expected || data["requestId"] != requestID || (e == nil) != (expected == "bound") {
			t.Fatalf("unexpected private CLI status: %s, %v", out.String(), e)
		}
	}
	manual, e := issue(origin, origin+"/ui/", "", false)
	if e != nil {
		t.Fatal(e)
	}
	if got := exchange(origin, Data{"code": manual["code"], "managedController": b.URL}); got != 403 {
		t.Fatalf("forged managed mode: %d", got)
	}
	if got := exchange(origin, Data{"code": manual["code"]}); got != 200 {
		t.Fatalf("manual still valid: %d", got)
	}
	managed, e := issue(origin, origin+"/ui/", "", true)
	if e != nil || managed["managedController"] != b.URL {
		t.Fatal("managed grant missing exact controller")
	}
	requestID := managed["requestId"].(string)
	status(requestID, "issued")
	if _, e := issue(origin, origin+"/ui/", "", true); e == nil {
		t.Fatal("pending grant replaced")
	}
	payload := Data{"code": managed["code"], "managedController": b.URL, "requestId": requestID}
	if got := exchange("http://127.0.0.1:9091", payload); got != 403 {
		t.Fatalf("wrong origin: %d", got)
	}
	if got := exchange(origin, Data{"code": managed["code"]}); got != 403 {
		t.Fatalf("managed grant exchanged as ordinary: %d", got)
	}
	if got := exchange(origin, Data{"code": managed["code"], "managedController": origin + "/wrong", "requestId": requestID}); got != 403 {
		t.Fatalf("wrong controller: %d", got)
	}
	if got := exchange(origin, payload); got != 200 {
		t.Fatalf("managed exchange: %d", got)
	}
	ack := response["managedAck"].(string)
	status(requestID, "exchanged")
	if got := exchange(origin, payload); got != 410 {
		t.Fatalf("managed replay: %d", got)
	}
	acknowledge := Data{"ack": ack, "managedController": b.URL, "requestId": requestID}
	if got := exchange(origin, Data{"ack": token(), "managedController": b.URL, "requestId": requestID}); got != 403 {
		t.Fatalf("forged acknowledgement: %d", got)
	}
	if got := exchange(origin, acknowledge); got != 200 {
		t.Fatalf("acknowledgement: %d", got)
	}
	status(requestID, "bound")
	// A concurrent config writer holds the same lock; status must wait rather
	// than assume the grant vanished, and add must not bypass that lock.
	lock, e := configLock(config)
	if e != nil {
		t.Fatal(e)
	}
	if e := cmd([]string{"add", "--config", config, "--id", "racing", "--url", "http://127.0.0.1:9099"}, io.Discard); e == nil {
		t.Fatal("add bypassed shared config lock")
	}
	go func() { time.Sleep(300 * time.Millisecond); lock.Close() }()
	var waiting bytes.Buffer
	if e := cmd([]string{"pair-status", "--config", config, "--id", b.ID, "--request-id", requestID, "--wait", "2"}, &waiting); e != nil {
		t.Fatalf("status failed to wait for busy config: %v", e)
	}
	if !strings.Contains(waiting.String(), `"state":"bound"`) {
		t.Fatal("missing bound state after wait")
	}
	if got := exchange(origin, acknowledge); got != 200 {
		t.Fatalf("ACK retry: %d", got)
	}
	existing, e := issue(origin, origin+"/ui/", "", true)
	if e != nil {
		t.Fatal(e)
	}
	existingID := existing["requestId"].(string)
	existingProof := Data{"code": existing["code"], "managedController": b.URL, "requestId": existingID, "alreadyBound": true}
	if got := exchange(origin, existingProof); got != 403 {
		t.Fatalf("missing read scope: %d", got)
	}
	auth = b.Read
	if got := exchange(origin, existingProof); got != 200 || response["readToken"] != nil {
		t.Fatalf("healthy binding proof: %d", got)
	}
	status(existingID, "bound")
	if got := exchange(origin, existingProof); got != 200 || response["readToken"] != nil {
		t.Fatalf("healthy proof retry: %d", got)
	}
	auth = ""
	cancel := func(requestID, expected string, issued bool) {
		t.Helper()
		var out bytes.Buffer
		e := cmd([]string{"pair-cancel", "--config", config, "--id", b.ID, "--request-id", requestID}, &out)
		var data Data
		if json.Unmarshal(out.Bytes(), &data) != nil || data["state"] != expected || data["requestId"] != requestID || (e == nil) != (expected == "cancelled") {
			t.Fatalf("unexpected cancel state: %v", e)
		}
		if expected == "cancelled" && data["credentialsMayHaveBeenIssued"] != issued {
			t.Fatal("incorrect credentials scope")
		}
	}
	cancel(existingID, "bound", false)
	status(existingID, "bound")
	pending, e := issue(origin, origin+"/ui/", "", true)
	if e != nil {
		t.Fatal(e)
	}
	pendingID := pending["requestId"].(string)
	before, e := os.ReadFile(config)
	if e != nil {
		t.Fatal(e)
	}
	cancel(token(), "unknown", false)
	status(pendingID, "issued")
	cancel(pendingID, "cancelled", false)
	cancel(pendingID, "cancelled", false)
	status(pendingID, "cancelled")
	if got := exchange(origin, Data{"code": pending["code"], "managedController": b.URL, "requestId": pendingID}); got != 410 {
		t.Fatalf("cancelled code replay: %d", got)
	}
	pending, e = issue(origin, origin+"/ui/", "", true)
	if e != nil {
		t.Fatal(e)
	}
	newID := pending["requestId"].(string)
	cancel(pendingID, "unknown", false)
	if got := exchange(origin, Data{"code": pending["code"], "managedController": b.URL, "requestId": newID}); got != 200 {
		t.Fatalf("new grant exchange: %d", got)
	}
	pendingAck := response["managedAck"].(string)
	cancel(newID, "cancelled", true)
	cancel(newID, "cancelled", true)
	if got := exchange(origin, Data{"ack": pendingAck, "managedController": b.URL, "requestId": newID}); got != 403 {
		t.Fatalf("cancelled ACK replay: %d", got)
	}
	after, e := os.ReadFile(config)
	if e != nil || !bytes.Equal(before, after) {
		t.Fatal("cancellation changed backend configuration")
	}

	expired, e := issue(origin, origin+"/ui/", "", true)
	if e != nil {
		t.Fatal(e)
	}
	g := grant{Digest: fullDigest(expired["code"].(string)), Expires: time.Now().Add(-time.Second), Origin: origin, Controller: b.URL, RequestID: expired["requestId"].(string), State: "issued"}
	if e := replace(grantPath(config, b.ID), encoded(g)); e != nil {
		t.Fatal(e)
	}
	if got := exchange(origin, Data{"code": expired["code"], "managedController": b.URL, "requestId": expired["requestId"]}); got != 410 {
		t.Fatalf("expired managed grant: %d", got)
	}
	cancel(g.RequestID, "expired", false)
	status(g.RequestID, "expired")
}
