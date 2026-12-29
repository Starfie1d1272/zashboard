package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func runtimeFixture(t *testing.T, p profile, out *bytes.Buffer) *application {
	t.Helper()
	t.Setenv("ZASHBOARD_CONFIG_DIR", isolatedTestState(t))
	s, e := localStore()
	if e != nil {
		t.Fatal(e.Message)
	}
	state := newProfiles()
	if e := s.mutate(profileFile, &state, func() *commandError {
		state.Active, state.Profiles[p.ID] = p.ID, p
		return nil
	}); e != nil {
		t.Fatal(e.Message)
	}
	return &application{timeout: time.Second, out: out, asJSON: true}
}

func TestRuleMutationReadback(t *testing.T) {
	for _, mode := range []string{"verified", "ignored", "reordered", "ambiguous", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			var writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /rules":
					typeName := "DOMAIN"
					domain := "target.example"
					other := "other.example"
					if mode == "ambiguous" {
						other = domain
					}
					if mode == "reordered" && writes.Load() > 0 {
						domain, other = other, domain
					}
					fmt.Fprintf(w, `{"rules":[{"index":0,"type":%q,"payload":%q,"proxy":"A","extra":{"disabled":%v}},{"index":1,"type":%q,"payload":%q,"proxy":"A","extra":{"disabled":false}}]}`,
						typeName, domain, writes.Load() > 0 && mode == "verified", typeName, other)
				case "PATCH /rules/disable":
					var payload map[int]bool
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload) != 1 || !payload[0] {
						t.Errorf("Wrong rule index PATCH: %v", payload)
					}
					writes.Add(1)
					if mode == "unsupported" {
						w.WriteHeader(405)
					} else {
						w.WriteHeader(204)
					}
				default:
					t.Errorf("Unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			a := runtimeFixture(t, profile{ID: "fixture", Transport: "http", Endpoint: srv.URL}, &bytes.Buffer{})
			ctx := context.Background()
			listed := a.rulesCommand(ctx, []string{"list"})
			if listed.State != "verified" {
				t.Fatalf("Could not list rules: %+v", listed)
			}
			fingerprint := listed.Data.(map[string]any)["rules"].([]ruleItem)[0].Fingerprint
			r := a.rulesCommand(ctx, []string{"disable", fingerprint})
			want := map[string]string{"verified": "verified", "ignored": "rule_unconfirmed", "reordered": "rules_changed",
				"ambiguous": "ambiguous_rule", "unsupported": "unsupported"}[mode]
			got := r.State
			if r.Error != nil {
				got = r.Error.Code
			}
			if got != want || (writes.Load() == 0) != (mode == "ambiguous") {
				t.Fatalf("state/code=%s expected=%s PATCH count=%d", got, want, writes.Load())
			}
		})
	}
}

func TestConnectionMutationExplicitScope(t *testing.T) {
	for _, mode := range []string{"id", "all", "noop", "stable", "smart", "not-smart"} {
		t.Run(mode, func(t *testing.T) {
			var writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /group/weights":
					if mode == "stable" {
						w.WriteHeader(404)
						return
					}
					fmt.Fprint(w, `{"weights":{}}`)
				case "GET /connections":
					if writes.Load() > 0 && mode != "noop" {
						if mode == "all" {
							fmt.Fprint(w, `{"connections":[{"id":"new-connection"}]}`)
						} else {
							fmt.Fprint(w, `{"connections":null}`)
						}
						return
					}
					smart := ""
					if mode == "smart" {
						smart = "target.example"
					}
					fmt.Fprintf(w, `{"connections":[{"id":"id-a","metadata":{"smartTarget":%q}}]}`, smart)
				default:
					want := "/connections/id-a"
					if mode == "all" {
						want = "/connections"
					}
					if mode == "smart" {
						want = "/connections/smart/id-a"
					}
					if r.Method != "DELETE" || r.URL.Path != want || mode == "stable" || mode == "not-smart" {
						t.Errorf("Unexpected mutation %s %s", r.Method, r.URL.Path)
						w.WriteHeader(404)
						return
					}
					writes.Add(1)
					w.WriteHeader(204)
				}
			}))
			defer srv.Close()
			a := runtimeFixture(t, profile{ID: "fixture", Transport: "http", Endpoint: srv.URL}, &bytes.Buffer{})
			ctx := context.Background()
			if r := a.connectionsCommand(ctx, []string{"close"}); r.Error == nil || r.Error.Code != "usage" {
				t.Fatal("Omitted ID must not imply close all")
			}
			args := []string{"close", "id-a"}
			if mode == "all" {
				args[1] = "--all"
			}
			if oneOf(mode, "stable", "smart", "not-smart") {
				args[0] = "penalize"
			}
			r := a.connectionsCommand(ctx, args)
			want := map[string]string{"id": "verified", "all": "verified", "noop": "connections_still_active", "stable": "unsupported",
				"smart": "accepted", "not-smart": "not_smart_connection"}[mode]
			got := r.State
			if r.Error != nil {
				got = r.Error.Code
			}
			if got != want || (writes.Load() == 0) != oneOf(mode, "stable", "not-smart") {
				t.Fatalf("state/code=%s expected=%s DELETE count=%d", got, want, writes.Load())
			}
			if mode == "all" && r.Data.(map[string]any)["otherActiveConnections"] != 1 {
				t.Fatal("A new connection must not invalidate the original target readback")
			}
		})
	}
}

func TestAuthenticatedWatchOverLocalTransport(t *testing.T) {
	listener, p := fixtureListener(t)
	p.TokenEnv = "ZS_WATCH_TEST_TOKEN"
	const token = "test-secret-not-for-output"
	t.Setenv(p.TokenEnv, token)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/logs" || r.Header.Get("Authorization") != "Bearer "+token ||
			r.URL.Query().Get("format") != "structured" || r.URL.Query().Get("token") != "" {
			t.Errorf("Unexpected watch path or auth header")
			w.WriteHeader(401)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		if r.URL.Query().Get("level") != "warning" {
			time.Sleep(100 * time.Millisecond)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := conn.Write(ctx, websocket.MessageText, fmt.Appendf(nil, `{"level":"warn","message":%q,"fields":[]}`, token)); err != nil {
			t.Error(err)
		}
	})}
	go func() { _ = srv.Serve(listener) }()
	defer srv.Close()
	var stdout bytes.Buffer
	a := runtimeFixture(t, p, &stdout)
	r := a.telemetryCommand(context.Background(), "logs", []string{"watch", "--format", "structured", "--level", "warning", "--limit", "1"})
	var sample struct {
		SchemaVersion int            `json:"schemaVersion"`
		Data          map[string]any `json:"data"`
	}
	if r.State != "verified" || json.Unmarshal(stdout.Bytes(), &sample) != nil || sample.SchemaVersion != 1 || sample.Data["kind"] != "sample" ||
		strings.Contains(stdout.String(), token) || !strings.Contains(stdout.String(), "[redacted]") {
		t.Fatalf("Unexpected log watch result: %+v", r)
	}
	stdout.Reset()
	r = a.telemetryCommand(context.Background(), "logs", []string{"watch", "--format", "structured", "--duration", "25ms"})
	if r.State != "verified" || r.Data.(map[string]any)["samples"] != 0 || r.Data.(map[string]any)["end"] != "duration" {
		t.Fatalf("Expected quiet log stream to finish at duration: %+v", r)
	}
}

func TestEmptyConnectionsMachineContract(t *testing.T) {
	const raw = `{"uploadTotal":9007199254740993,"downloadTotal":0,"connections":null,"memory":42}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/connections" {
			t.Errorf("Unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Upgrade") != "websocket" {
			fmt.Fprint(w, raw)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := conn.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	var out bytes.Buffer
	a := runtimeFixture(t, profile{ID: "fixture", Transport: "http", Endpoint: srv.URL}, &out)
	assertSnapshot := func(data json.RawMessage) {
		t.Helper()
		var snap map[string]json.RawMessage
		if err := json.Unmarshal(data, &snap); err != nil || string(snap["connections"]) != "[]" ||
			string(snap["uploadTotal"]) != "9007199254740993" || string(snap["memory"]) != "42" {
			t.Fatalf("Unexpected machine snapshot: %s", data)
		}
	}
	type output struct {
		State string          `json:"state"`
		Data  json.RawMessage `json:"data"`
	}
	if exit := a.run(context.Background(), []string{"--json", "connections", "list"}); exit != 0 {
		t.Fatalf("List exited %d", exit)
	}
	var listed output
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil || listed.State != "verified" {
		t.Fatalf("Unexpected list output: %s", out.Bytes())
	}
	assertSnapshot(listed.Data)
	out.Reset()
	if exit := a.run(context.Background(), []string{"--json", "connections", "watch", "--limit", "1"}); exit != 0 {
		t.Fatalf("Watch exited %d", exit)
	}
	dec := json.NewDecoder(&out)
	var watched, summary output
	if err := dec.Decode(&watched); err != nil || watched.State != "verified" {
		t.Fatal("Missing watch sample")
	}
	var event struct {
		Sample json.RawMessage `json:"sample"`
	}
	if err := json.Unmarshal(watched.Data, &event); err != nil {
		t.Fatal(err)
	}
	assertSnapshot(event.Sample)
	if err := dec.Decode(&summary); err != nil || summary.State != "verified" {
		t.Fatal("Missing watch summary")
	}
}
