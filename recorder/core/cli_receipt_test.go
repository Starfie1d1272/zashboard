package recorder

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCLIReceiptExactBindingAndJournalSource(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	origin := "https://dashboard.example"
	b := Backend{ID: "lab", URL: "http://127.0.0.1:19090", Aliases: []string{"http://localhost:19090"}, Read: token(), Receipt: token(), Secret: "controller-secret-fixture", Origins: []string{origin}}
	s := httptest.NewUnstartedServer(nil)
	c := Config{Version: 1, Listen: s.Listener.Addr().String(), Collector: "fixture", Interval: 30, Budget: 8 << 20, Backends: []Backend{b}}
	if e := save(config, c); e != nil {
		t.Fatal(e)
	}
	h, e := openHistory(dir, b, c.Budget)
	if e != nil {
		t.Fatal(e)
	}
	svc := service{c, config, map[string]*history{"lab": h}}
	var mu sync.Mutex
	calls := 0
	s.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer "+b.Secret {
			t.Error("Controller secret used for Recorder")
		}
		svc.ServeHTTP(w, r)
	})
	s.Start()
	defer s.Close()
	at := now()
	value := "old"
	op := CLIOperation{ID: "cli-one", At: at, Action: "select", Group: "fixture", Requested: "new", Outcome: "accepted", Before: &CLISelection{Now: &value}}
	r := RecordCLIOperation(context.Background(), config, "http://LOCALHOST:19090/", op)
	if r.State != "stored" || r.OperationID != op.ID || r.BackendID != b.ID {
		t.Fatalf("valid alias receipt was not stored: %+v", r)
	}
	r = RecordCLIOperation(context.Background(), config, "http://127.0.0.1:19999", op)
	if r.State != "skipped" || r.Reason != "controller_not_registered" {
		t.Fatal("unmatched controller did not skip")
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 2 {
		t.Fatal("unmatched controller contacted Recorder")
	}
	call := func(method, route, auth, origin, body string) (int, []byte) {
		req, _ := http.NewRequest(method, s.URL+"/v1/backends/lab/"+route, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+auth)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, e := s.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}
	code, raw := call("GET", "history?kind=operation&source=cli-receipt", b.Read, "", "")
	var page struct{ Events []Event }
	if code != 200 || json.Unmarshal(raw, &page) != nil || len(page.Events) != 1 || page.Events[0].Source != cliReceiptSource || page.Events[0].Data["operationId"] != op.ID {
		t.Fatal("CLI receipt was not queryable as its own source")
	}
	if strings.Contains(string(raw), b.Read) || strings.Contains(string(raw), b.Receipt) || strings.Contains(string(raw), b.Secret) {
		t.Fatal("credential persisted")
	}
	op.Source = cliReceiptSource
	body, _ := json.Marshal(op)
	if code, _ := call("POST", "operations", b.Receipt, origin, string(body)); code != 403 {
		t.Fatal("browser origin claimed CLI source")
	}
	op.Source = ""
	body, _ = json.Marshal(op)
	if code, _ := call("POST", "operations", b.Receipt, origin, string(body)); code != 409 {
		t.Fatal("cross-source ID relabelling accepted")
	}
	op.ID = "browser-one"
	body, _ = json.Marshal(op)
	if code, _ := call("POST", "operations", b.Receipt, origin, string(body)); code != 200 {
		t.Fatal("existing browser receipt contract broken")
	}
	code, raw = call("GET", "history?kind=operation&source=dashboard-receipt", b.Read, "", "")
	page.Events = nil
	if code != 200 || json.Unmarshal(raw, &page) != nil || len(page.Events) != 1 || page.Events[0].Source != dashboardReceiptSource {
		t.Fatal("existing browser source lost")
	}
}

func TestCLIReceiptNoPostToOldOrMismatchedService(t *testing.T) {
	for _, tc := range []struct {
		name, controller string
		sources          []string
		want             string
	}{
		{"older", "http://127.0.0.1:19090", nil, "skipped"},
		{"mismatch", "http://127.0.0.1:19091", []string{cliReceiptSource}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Backend{ID: "lab", URL: "http://127.0.0.1:19090", Read: token(), Receipt: token()}
			var mu sync.Mutex
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls++
				mu.Unlock()
				if r.Method != "GET" || r.URL.Path != "/v1/backends/lab/capabilities" || r.Header.Get("Authorization") != "Bearer "+b.Read {
					t.Error("unexpected request to incompatible service")
				}
				reply(w, 200, Data{"version": 1, "backendId": b.ID, "controllerUrl": tc.controller, "receipt": true, "receiptSources": tc.sources})
			}))
			defer s.Close()
			c := Config{Version: 1, Listen: s.Listener.Addr().String(), Collector: "fixture", Interval: 30, Budget: 8 << 20, Backends: []Backend{b}}
			p := filepath.Join(t.TempDir(), "config.json")
			if e := save(p, c); e != nil {
				t.Fatal(e)
			}
			op := CLIOperation{ID: "op", At: now(), Action: "select", Group: "g", Requested: "n", Outcome: "accepted"}
			r := RecordCLIOperation(context.Background(), p, b.URL, op)
			mu.Lock()
			defer mu.Unlock()
			if r.State != tc.want || calls != 1 {
				t.Fatalf("unsupported service should not receive receipt: %+v", r)
			}
		})
	}
}
