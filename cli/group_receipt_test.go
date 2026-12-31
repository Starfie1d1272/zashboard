package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	recorder "github.com/Starfie1d1272/zashboard/recorder/core"
)

func TestGroupReceiptOutcomeAndIndependentCleanup(t *testing.T) {
	var mu sync.Mutex
	mode, current, fixed := "normal", "old", ""
	cleanupAttempted := false
	a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /group/g":
			fixtureReply(w, map[string]any{"name": "g", "type": "URLTest", "all": []string{"old", "new"}, "now": current, "fixed": fixed})
		case "PUT /proxies/g":
			if mode == "reject" {
				w.WriteHeader(400)
				return
			}
			if mode == "unknown" {
				w.WriteHeader(503)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			fixed, current = body["name"], body["name"]
			w.WriteHeader(204)
		case "DELETE /proxies/g":
			fixed = ""
			w.WriteHeader(204)
		case "GET /connections":
			fmt.Fprint(w, `{"connections":[{"id":"fixture-old","chains":["old","g"]}]}`)
		case "DELETE /connections/fixture-old":
			cleanupAttempted = true
			w.WriteHeader(503)
		default:
			t.Errorf("unexpected Controller request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	})
	p, c, e := a.target(context.Background())
	if e != nil {
		t.Fatal("missing fixture profile")
	}
	c.http.CloseIdleConnections()
	readToken, receiptToken := strings.Repeat("r", 32), strings.Repeat("w", 32)
	var ops []recorder.CLIOperation
	deny := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/backends/lab/capabilities":
			if r.Header.Get("Authorization") != "Bearer "+readToken {
				t.Error("incorrect capability scope")
			}
			fixtureReply(w, map[string]any{"version": 1, "backendId": "lab", "controllerUrl": p.Endpoint, "receipt": true, "receiptSources": []string{"dashboard-receipt", "cli-receipt"}})
		case "POST /v1/backends/lab/operations":
			if r.Header.Get("Authorization") != "Bearer "+receiptToken {
				t.Error("incorrect receipt scope")
			}
			var op recorder.CLIOperation
			if json.NewDecoder(r.Body).Decode(&op) != nil {
				t.Error("invalid receipt")
			}
			ops = append(ops, op)
			if mode == "cleanup" && !cleanupAttempted {
				t.Error("receipt delayed group cleanup")
			}
			if deny {
				w.WriteHeader(503)
				return
			}
			fixtureReply(w, map[string]any{"id": op.ID, "stored": true})
		default:
			t.Errorf("unexpected Recorder request")
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	config := filepath.Join(t.TempDir(), "config.json")
	backend := recorder.Backend{ID: "lab", URL: p.Endpoint, Read: readToken, Receipt: receiptToken}
	raw, _ := json.Marshal(recorder.Config{Version: 1, Listen: server.Listener.Addr().String(), Collector: "fixture", Interval: 30, Budget: 8 << 20, Backends: []recorder.Backend{backend}})
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	a.receiptConfigPath = func() (string, error) { reads++; return config, nil }
	ctx := context.Background()
	check := func(args []string, want, receiptState string) result {
		t.Helper()
		r := a.groupsCommand(ctx, args)
		d, ok := r.Data.(map[string]any)
		if !ok {
			t.Fatal("result missing data")
		}
		got, ok := d["operationReceipt"].(recorder.CLIReceiptResult)
		if !ok || got.State != receiptState || r.State != want {
			t.Fatalf("wrong group/receipt state: %s %+v", r.State, got)
		}
		output, _ := json.Marshal(d)
		if strings.Contains(string(output), readToken) || strings.Contains(string(output), receiptToken) {
			t.Fatal("Recorder credential in result")
		}
		return r
	}
	check([]string{"select", "g", "new"}, "verified", "stored")
	check([]string{"select", "g", "new", "--close-old-connections"}, "verified", "skipped")
	check([]string{"select", "g", "old", "--no-record-receipt"}, "verified", "skipped")
	check([]string{"select", "g", "missing"}, "failed", "skipped")
	if reads != 1 {
		t.Fatal("no-op, opt-out, or validation read Recorder config")
	}
	check([]string{"unpin", "g"}, "verified", "stored")
	mu.Lock()
	mode = "reject"
	mu.Unlock()
	check([]string{"select", "g", "new"}, "failed", "stored")
	mu.Lock()
	mode = "unknown"
	mu.Unlock()
	check([]string{"select", "g", "new"}, "unknown", "stored")
	mu.Lock()
	mode = "normal"
	deny = true
	mu.Unlock()
	check([]string{"select", "g", "old"}, "verified", "unknown")
	mu.Lock()
	deny = false
	mode = "cleanup"
	mu.Unlock()
	r := check([]string{"select", "g", "new", "--close-old-connections"}, "partial", "stored")
	if r.Data.(map[string]any)["selectionState"] != "verified" {
		t.Fatal("cleanup failure erased successful selection")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ops) != 6 || ops[0].Outcome != "accepted" || ops[0].Source != "cli-receipt" || ops[0].Before == nil || ops[0].Observed == nil || ops[0].ObservedAt == "" || ops[1].Action != "unpin" ||
		ops[2].Outcome != "rejected" || ops[2].Observed != nil || ops[3].Outcome != "unknown" || ops[3].Observed != nil || ops[5].Outcome != "accepted" || ops[5].Observed == nil {
		t.Fatal("receipt outcome or observation fabricated/lost")
	}
	seen := map[string]bool{}
	for _, op := range ops {
		if op.ID == "" || seen[op.ID] {
			t.Fatal("non-unique operation ID")
		}
		seen[op.ID] = true
	}
}
