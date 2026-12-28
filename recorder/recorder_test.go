package main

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
		node := Data{"name": "region-a", "type": "ss", "extra": Data{target: Data{"history": []Data{{"time": ts, "delay": 17}}}}}
		switch r.URL.Path {
		case "/version":
			json.NewEncoder(w).Encode(Data{"version": "fixture", "secret": secret})
		case "/proxies":
			json.NewEncoder(w).Encode(Data{"proxies": Data{"Auto": Data{"name": "Auto", "type": "Smart", "now": "predicted-not-proof", "all": []string{"region-a"}}, "region-a": node}})
		case "/providers/proxies":
			json.NewEncoder(w).Encode(Data{"providers": Data{"airport": Data{"proxies": []Data{node}, "url": "https://subs.invalid/" + secret}}})
		case "/connections":
			json.NewEncoder(w).Encode(Data{"connections": []Data{{"id": "sample-c", "upload": 12345, "download": 999, "chains": []string{"real-node", "Auto"}, "metadata": Data{"host": "chat.example", "destinationIP": "203.0.113.9", "destinationPort": "443", "process": "Browser", "authorization": secret}}}})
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
	if !bytes.Contains(data, []byte("real-node")) || !bytes.Contains(data, []byte("203.0.113.9")) || bytes.Contains(data, []byte("predicted-not-proof")) {
		t.Fatal("actual chain missing")
	}
	raw, _ := os.ReadFile(h.path)
	if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("name:pass")) {
		t.Fatal("credential leak")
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
	link, e := pairLink(config, c, b, origin, origin+"/ui/")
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
	t.Logf("2500 samples, 64KiB hard cap, final journal=%d bytes, retained rows=%d", h.size, len(h.rows))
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
