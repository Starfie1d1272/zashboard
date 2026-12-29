package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func maintenanceFixture(t *testing.T, h http.HandlerFunc) *application {
	t.Helper()
	t.Setenv("ZASHBOARD_CONFIG_DIR", filepath.Join(t.TempDir(), "config"))
	t.Setenv("ZASHBOARD_TEST_MAINT_TOKEN", "private-controller-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-controller-token" {
			t.Error("request did not use the selected profile credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h(w, r)
	}))
	t.Cleanup(server.Close)
	a := &application{timeout: time.Second}
	r := a.profileCommand([]string{"add", "fixture", "--url", server.URL, "--token-env", "ZASHBOARD_TEST_MAINT_TOKEN"})
	if r.Error != nil {
		t.Fatalf("fixture profile: %v", r.Error)
	}
	a.profileID = "fixture"
	return a
}

func TestRuntimePatchPreservesEnableAndChecksEffectiveValue(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, reply, state string }{
		{"verified readback", `{"tun":{"enable":true,"stack":"Mixed"}}`, "verified"},
		{"unchanged despite 204", `{"tun":{"enable":true,"stack":"System"}}`, "failed"},
		{"enable disappeared", `{"tun":{"stack":"Mixed"}}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/configs" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				switch requests.Add(1) {
				case 1:
					if r.Method != "GET" {
						t.Errorf("must read before patch: %s", r.Method)
					}
					fmt.Fprint(w, `{"tun":{"enable":true,"stack":"System","other":true},"tuic-server":{"private-key":"secret-should-not-be-echoed"}}`)
				case 2:
					var got map[string]any
					want := map[string]any{"tun": map[string]any{"enable": true, "stack": "mixed"}}
					if r.Method != "PATCH" || json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("PATCH does not preserve enable only: %s %#v", r.Method, got)
					}
					w.WriteHeader(http.StatusNoContent)
				case 3:
					if r.Method != "GET" {
						t.Errorf("must read after patch: %s", r.Method)
					}
					fmt.Fprint(w, tc.reply)
				default:
					t.Error("unexpected extra request")
				}
			})
			if got := a.configCommand(ctx, []string{"set", "tun.stack", "mixed"}); got.State != tc.state || requests.Load() != 3 {
				t.Fatalf("unexpected result: %v %+v (%d requests)", got.State, got.Error, requests.Load())
			}
		})
	}
}

func TestRuntimeConfigReadFiltersCredentialsAndRejectsUnsafeFields(t *testing.T) {
	var requests atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/configs" || r.Method != "GET" {
			t.Errorf("unsafe operation: %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"mode":"rule","allow-lan":true,"port":7890,"ss-config":"private-ss-value","authentication":["private-user-pass"],"interface-name":"private-controller-token","tuic-server":{"enable":false,"token":["private-tuic-token"],"private-key":"private-tuic-key"}}`)
	})
	for _, args := range [][]string{
		{"set", "tuic-server.token", "should-not-be-sent"},
		{"set", "allow-lan", "yes"},
		{"set", "port", "65536"},
		{"get", "ss-config"},
	} {
		if r := a.configCommand(context.Background(), args); r.Error == nil || r.Error.exit != 2 {
			t.Errorf("unsafe input did not fail validation: %v", args)
		}
	}
	r := a.configCommand(context.Background(), []string{"get"})
	out, _ := json.Marshal(r)
	have := string(out) + r.human
	if requests.Load() != 1 || r.State != "verified" || !strings.Contains(have, `"allow-lan":true`) || !strings.Contains(have, `"tuic-server.enable":false`) || strings.Contains(have, "private-") || strings.Contains(have, "authentication") {
		t.Fatalf("unsafe or invalid readback: %v", have)
	}
}

func TestRuntimeReloadVerifiesPostconditionWithoutEchoingPayload(t *testing.T) {
	var writes atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "PUT /configs":
			writes.Add(1)
			var req map[string]string
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["payload"] != "mode: direct\n# synthetic-private-payload\n" || r.URL.Query().Get("force") != "true" {
				t.Errorf("unexpected reload input: %#v", req)
			}
			w.WriteHeader(http.StatusNoContent)
		case "GET /configs":
			fmt.Fprint(w, `{"mode":"direct"}`)
		case "GET /rules":
			fmt.Fprint(w, `{"rules":[]}`)
		case "GET /proxies":
			fmt.Fprint(w, `{"proxies":{}}`)
		case "GET /version":
			fmt.Fprint(w, `{"meta":true,"version":"v1.19.36"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	for _, want := range []string{"direct", "global"} {
		a.in = strings.NewReader("mode: direct\n# synthetic-private-payload\n")
		r := a.configCommand(context.Background(), []string{"reload", "--payload-stdin", "--force", "--expect", "mode=" + want})
		out, _ := json.Marshal(r)
		if (want == "direct" && r.State != "verified") || (want == "global" && r.State != "failed") || strings.Contains(string(out), "synthetic-private-payload") {
			t.Errorf("unexpected result: %s", out)
		}
	}
	if writes.Load() != 2 {
		t.Errorf("reload writes = %d, want one per command", writes.Load())
	}
}

func TestControllerDNSAndCacheDoNotProbeOtherDestinations(t *testing.T) {
	var requests atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			if r.Method != "GET" || r.URL.Path != "/dns/query" || r.URL.Query().Get("name") != "_srv.fixture.test" || r.URL.Query().Get("type") != "SRV" {
				t.Errorf("unexpected DNS request: %s %s", r.Method, r.URL)
			}
			fmt.Fprint(w, `{"Status":3,"Question":[{"Name":"_srv.fixture.test.","Qtype":33,"Qclass":1}]}`)
		case 2:
			if r.Method != "POST" || r.URL.Path != "/cache/fakeip/flush" {
				t.Errorf("unexpected cache request: %s %s", r.Method, r.URL)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("an unrelated probe was issued")
		}
	})
	dns := a.dnsCommand(context.Background(), []string{"query", "_srv.fixture.test", "--type", "srv"})
	if data, ok := dns.Data.(dnsResponse); !ok || dns.State != "verified" || *data.Status != 3 {
		t.Fatalf("DNS must report NXDOMAIN without losing the observation: %#v", dns)
	}
	if cache := a.cacheCommand(context.Background(), []string{"flush", "fakeip"}); cache.State != "accepted" || requests.Load() != 2 {
		t.Fatalf("cache must be accepted-only and not queried again: %#v", cache)
	}
}

func TestSmartUpgradeProtectsChannelAndVerifiesSameFamily(t *testing.T) {
	var writes atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /upgrade":
			writes.Add(1)
			if q := r.URL.Query(); q.Get("channel") != "alpha" || q.Has("force") {
				t.Errorf("incorrect self-upgrade route: %v", q)
			}
			fmt.Fprint(w, `{"status":"ok"}`)
		case "GET /version":
			version := "alpha-smart-aaaa"
			if writes.Load() > 0 {
				version = "alpha-smart-bbbb"
			}
			fmt.Fprintf(w, `{"meta":true,"version":%q}`, version)
		case "GET /configs":
			fmt.Fprint(w, `{"mode":"rule"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
	})
	args := []string{"upgrade", "--ownership", "standalone", "--scope", "controller", "--channel"}
	if r := a.coreCommand(context.Background(), append(args, "release")); r.State != "unsupported" || writes.Load() != 0 {
		t.Fatalf("Smart release upgrade was not blocked: %#v", r)
	}
	if r := a.coreCommand(context.Background(), append(args, "alpha")); r.State != "verified" || writes.Load() != 1 {
		t.Fatalf("Smart alpha upgrade did not reconnect and verify new version: %#v", r)
	}
}

func TestCoreWriteIsNotReplayedOnDroppedResponse(t *testing.T) {
	var writes atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /version":
			fmt.Fprint(w, `{"meta":true,"version":"v1.19.36"}`)
		case "GET /configs":
			fmt.Fprint(w, `{"mode":"rule"}`)
		case "POST /restart":
			writes.Add(1)
			conn, _, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Errorf("fixture cannot drop connection: %v", e)
				return
			}
			conn.Close()
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
	})
	a.timeout = 350 * time.Millisecond
	if r := a.coreCommand(context.Background(), []string{"restart", "--ownership", "standalone", "--scope", "controller"}); r.State != "unknown" || writes.Load() != 1 {
		t.Fatalf("expected one uncertain restart request, got %d: %#v", writes.Load(), r)
	}
}

func TestMaintenanceAssetRoutesAndUnsupportedMode(t *testing.T) {
	var writes atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /version":
			fmt.Fprint(w, `{"meta":true,"version":"alpha-smart-deadbeef"}`)
		case "POST /cache/smart/flush/sample 配置.yaml":
			writes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "POST /upgrade/lgbm", "POST /upgrade/ui":
			writes.Add(1)
			fmt.Fprint(w, `{"status":"ok"}`)
		case "POST /configs/geo":
			writes.Add(1)
			w.WriteHeader(http.StatusMethodNotAllowed)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	for _, r := range []result{
		a.smartMaintenanceCommand(ctx, []string{"cache", "flush", "--config", "sample 配置.yaml"}),
		a.smartMaintenanceCommand(ctx, []string{"model", "update"}),
		a.controllerUICommand(ctx, []string{"update"}),
	} {
		if r.State != "accepted" {
			t.Errorf("expected accepted maintenance result: %+v", r)
		}
	}
	if r := a.geoCommand(ctx, []string{"update"}); r.State != "unsupported" || r.Error.HTTPStatus != http.StatusMethodNotAllowed || writes.Load() != 4 {
		t.Fatalf("geo disabled or endpoint mismatch: %#v", r)
	}
}

func TestMaintenance5xxAfterMutationIsUnknownWithoutReplay(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func(*application) result
	}{
		{"patch configuration", func(a *application) result {
			return a.configCommand(ctx, []string{"set", "mode", "direct"})
		}},
		{"reload configuration", func(a *application) result {
			return a.configCommand(ctx, []string{"reload", "--current"})
		}},
		{"DNS cache", func(a *application) result {
			return a.cacheCommand(ctx, []string{"flush", "dns"})
		}},
		{"Geo databases", func(a *application) result {
			return a.geoCommand(ctx, []string{"update"})
		}},
		{"external UI", func(a *application) result {
			return a.controllerUICommand(ctx, []string{"update"})
		}},
		{"Smart cache", func(a *application) result {
			return a.smartMaintenanceCommand(ctx, []string{"cache", "flush", "--all"})
		}},
		{"Smart model", func(a *application) result {
			return a.smartMaintenanceCommand(ctx, []string{"model", "update"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var applied atomic.Int32
			a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/version" {
					fmt.Fprint(w, `{"meta":true,"version":"alpha-smart-fixture"}`)
					return
				}
				if !oneOf(r.Method, "PATCH", "PUT", "POST") {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				applied.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			})
			r := tc.run(a)
			if r.State != "unknown" || r.Error == nil || r.Error.HTTPStatus != http.StatusInternalServerError || applied.Load() != 1 {
				t.Fatalf("mutation was not classified as uncertain or was replayed: %+v applied=%d", r, applied.Load())
			}
		})
	}
}

func TestCore5xxAfterUpgradeStillVerifiesNewVersion(t *testing.T) {
	var writes atomic.Int32
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /upgrade":
			writes.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "GET /version":
			version := "v1.19.36"
			if writes.Load() != 0 {
				version = "v1.19.37"
			}
			fmt.Fprintf(w, `{"meta":true,"version":%q}`, version)
		case "GET /configs":
			fmt.Fprint(w, `{"mode":"rule"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})
	r := a.coreCommand(context.Background(), []string{"upgrade", "--ownership", "standalone", "--scope", "controller", "--channel", "release"})
	if r.State != "verified" || writes.Load() != 1 {
		t.Fatalf("independent new version readback was not checked after ambiguous write: %+v writes=%d", r, writes.Load())
	}
	data := r.Data.(map[string]any)
	if data["acknowledged"] != false || data["writeHTTPStatus"] != http.StatusBadGateway || data["afterVersion"] != "v1.19.37" {
		t.Fatalf("ambiguous write evidence lost: %+v", data)
	}
}
