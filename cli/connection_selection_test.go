package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const connectionFilterFixture = `{"downloadTotal":42,"connections":[
{"id":"old-a","metadata":{"host":"Alpha.example","sniffHost":"alt-a.example","sourceIP":"192.168.1.2","destinationIP":"1.2.3.4","process":"Client","processPath":"/opt/client"},"rule":"DOMAIN","rulePayload":"example","chains":["Exit","Group A"]},
{"id":"old-b","metadata":{"host":"","sniffHost":"alpha.example","sourceIP":"192.168.1.2","destinationIP":"1.2.3.5","processPath":"/opt/client"},"rule":"DOMAIN","rulePayload":"example","chains":["Exit","Group A"]},
{"id":"unrelated","metadata":{"host":"alpha.example","sourceIP":"192.168.1.3","destinationIP":"1.2.3.4","process":"Other"},"rule":"MATCH","chains":["Exit","Group B"]}]}`

func TestConnectionsFilterAndSelectedCloseSnapshot(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var gets int
	var deleted []string
	after := `{"downloadTotal":43,"connections":[
{"id":"old-b","metadata":{"host":"alpha.example","sourceIP":"192.168.1.2"},"chains":["Exit","Group A"]},
{"id":"new-match","metadata":{"host":"alpha.example","sourceIP":"192.168.1.2"},"chains":["Exit","Group A"]},
{"id":"unrelated","metadata":{"host":"alpha.example","sourceIP":"192.168.1.3"},"chains":["Exit","Group B"]}]}`
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/connections":
			gets++
			if gets < 3 {
				fmt.Fprint(w, connectionFilterFixture)
			} else {
				fmt.Fprint(w, after)
			}
		case r.Method == "DELETE" && r.URL.Path == "/connections/old-a":
			deleted = append(deleted, "old-a")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "DELETE" && r.URL.Path == "/connections/old-b":
			deleted = append(deleted, "old-b")
			w.WriteHeader(http.StatusInternalServerError)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	filter := []string{"--host", "ALPHA.EXAMPLE", "--source-ip", "192.168.1.2", "--process", "client", "--rule", "DOMAIN: example", "--chain", "Group A"}
	r := a.connectionsCommand(ctx, append([]string{"list"}, filter...))
	if r.State != "verified" {
		t.Fatalf("filtered list failed: %+v", r.Error)
	}
	raw, _ := json.Marshal(r.Data)
	var view struct {
		Connections []connectionIdentity `json:"connections"`
		TotalActive int                  `json:"totalActiveConnections"`
		Matched     int                  `json:"matchedTargets"`
	}
	if json.Unmarshal(raw, &view) != nil || view.TotalActive != 3 || view.Matched != 2 || len(view.Connections) != 2 || view.Connections[0].ID != "old-a" || view.Connections[1].ID != "old-b" {
		t.Fatal("wrong filtered selection")
	}
	r = a.connectionsCommand(ctx, append([]string{"close"}, filter...))
	if r.State != "unknown" || r.Error.Code != "connections_still_active" {
		t.Fatalf("partial failure misreported: %+v", r.Error)
	}
	batch := r.Data.(map[string]any)["batch"].(connectionCloseBatch)
	if batch.ObservedTargets != 2 || batch.RequestsSent != 2 || batch.RemainingTargets == nil || *batch.RemainingTargets != 1 ||
		batch.Items[0].ID != "old-a" || batch.Items[0].Request != "accepted" || batch.Items[0].Effect != "absent" ||
		batch.Items[1].ID != "old-b" || batch.Items[1].Request != "unknown" || batch.Items[1].Effect != "active" {
		t.Fatalf("wrong per-ID receipts: %+v", batch)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 2 || gets != 3 {
		t.Fatalf("wrong request counts GET=%d DELETE=%d", gets, len(deleted))
	}
}

func TestConnectionsFilterLiteralRegexAndNoWritesOnInvalidOrEmpty(t *testing.T) {
	ctx := context.Background()
	var requests int
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != "GET" || r.URL.Path != "/connections" {
			t.Error("unexpected mutation")
		}
		fmt.Fprint(w, connectionFilterFixture)
	})
	for _, args := range [][]string{
		{"close", "--host", ""}, {"close", "--source-ip", "garbage"}, {"close", "--regex", "("},
		{"close", "--host", "first", "--host", "other"}, {"close", "old-a", "old-a"}, {"close", "old-a", "--all"}, {"close", "--all", "--chain", "Group A"},
	} {
		if r := a.connectionsCommand(ctx, args); r.State != "failed" {
			t.Errorf("invalid input accepted: %v", args)
		}
	}
	if requests != 0 {
		t.Fatal("invalid selection reached Controller")
	}
	r := a.connectionsCommand(ctx, []string{"close", "--match", "alpha.*"})
	batch := r.Data.(map[string]any)["batch"].(connectionCloseBatch)
	if r.State != "verified" || batch.WriteSent || batch.ObservedTargets != 0 || requests != 1 {
		t.Fatal("literal match behaved as regex or issued a write")
	}
	r = a.connectionsCommand(ctx, []string{"list", "--regex", "(?i)^alpha[.]example$", "--destination-ip", "1.2.3.4"})
	raw, _ := json.Marshal(r.Data)
	var v struct {
		Connections []connectionIdentity `json:"connections"`
	}
	if r.State != "verified" || json.Unmarshal(raw, &v) != nil || len(v.Connections) != 2 {
		t.Fatalf("explicit regex/destination filter failed")
	}
}

func TestConnectionsCloseExplicitIDsAndReadbackFailure(t *testing.T) {
	ctx := context.Background()
	var calls []string
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch len(calls) {
		case 1:
			fmt.Fprint(w, connectionFilterFixture)
		case 2:
			if r.URL.Path != "/connections/old-a" {
				t.Error("unobserved ID mutated")
			}
			w.WriteHeader(http.StatusNoContent)
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Error("unexpected request")
		}
	})
	r := a.connectionsCommand(ctx, []string{"close", "old-a", "already-gone"})
	if r.State != "unknown" || r.Error.Code != "connection_readback" {
		t.Fatal("unverified close reported success")
	}
	batch := r.Data.(map[string]any)["batch"].(connectionCloseBatch)
	if batch.RemainingTargets != nil || batch.Items[0].Effect != "unknown" || batch.Items[1].Request != "not_sent" ||
		!reflect.DeepEqual(calls, []string{"GET /connections", "DELETE /connections/old-a", "GET /connections"}) {
		t.Fatalf("unexpected receipts/calls: %+v %v", batch, calls)
	}
	// Explicitly selecting no current members never sends a broad DELETE.
	if strings.Contains(r.human, "all closed") {
		t.Fatal("misleading output")
	}
}

func TestFilteredConnectionListRedactsExactControllerCredential(t *testing.T) {
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"connections":[{"id":"private-controller-token","metadata":{"host":"private-controller-token.example"}},{"id":"normal","metadata":{"host":"normal.example"}}]}`)
	})
	r := a.connectionsCommand(context.Background(), []string{"list", "--host", "example"})
	if r.State != "verified" {
		t.Fatal("filtered list failed")
	}
	raw, _ := json.Marshal(r.Data)
	if strings.Contains(r.human, "private-controller-token") || strings.Contains(string(raw), "private-controller-token") {
		t.Fatal("exact Controller credential disclosed")
	}
	if !strings.Contains(r.human, "normal.example") || !strings.Contains(string(raw), "normal.example") {
		t.Fatal("normal host should not be hidden")
	}
}
