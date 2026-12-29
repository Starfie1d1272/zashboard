package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDashboardSettingsRoundTripAndScope(t *testing.T) {
	ctx := context.Background()
	var requests []string
	var stored = `{"config/language":"zh-CN","config/auto-theme":"true"}`
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method)
		if r.URL.Path != "/storage/zashboard" || r.URL.RawQuery != "" {
			t.Errorf("unexpected route %s", r.URL.Path)
		}
		switch r.Method {
		case "GET":
			fmt.Fprint(w, stored)
		case "PUT":
			var got map[string]string
			want := map[string]string{"config/language": "zh-CN", "config/auto-theme": "false", "config/default-theme": "dark"}
			if json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("bad merge: %#v", got)
			}
			raw, _ := json.Marshal(got)
			stored = string(raw)
			w.WriteHeader(http.StatusNoContent)
		case "DELETE":
			stored = "null"
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("unexpected method")
		}
	})
	a.in = strings.NewReader(`{"config/auto-theme":false,"config/default-theme":"dark"}`)
	if r := a.uiCommand(ctx, []string{"settings", "put"}); r.State != "verified" {
		t.Fatalf("put failed: %+v", r.Error)
	}
	filename := filepath.Join(t.TempDir(), "settings.json")
	if r := a.uiCommand(ctx, []string{"settings", "export", filename}); r.State != "verified" {
		t.Fatalf("export failed: %+v", r.Error)
	}
	data, err := os.ReadFile(filename)
	var out map[string]string
	if err != nil || json.Unmarshal(data, &out) != nil || len(out) != 3 || out["config/auto-theme"] != "false" {
		t.Fatalf("bad export")
	}
	if r := a.uiCommand(ctx, []string{"settings", "export", filename}); r.State != "failed" {
		t.Fatal("overwrote existing file")
	}
	if r := a.uiCommand(ctx, []string{"settings", "import", filename}); r.State != "verified" {
		t.Fatalf("import failed: %+v", r.Error)
	}
	if r := a.uiCommand(ctx, []string{"settings", "delete"}); r.State != "verified" {
		t.Fatalf("delete failed: %+v", r.Error)
	}
	if r := a.uiCommand(ctx, []string{"settings", "get"}); r.State != "verified" || r.Data.(dashboardSettingsView).Present {
		t.Fatal("deleted namespace still present")
	}
	want := []string{"GET", "PUT", "GET", "GET", "GET", "GET", "GET", "DELETE", "GET", "GET"}
	if !reflect.DeepEqual(requests, want) {
		t.Fatalf("wrong requests: %v", requests)
	}
}

func TestDashboardSettingsRejectsUnsafeAndUnconfirmed(t *testing.T) {
	ctx := context.Background()
	var stored = `{"config/language":"zh-CN","setup/token":"secret-value","config/import-settings-url":"https://private.invalid/token","config/default-theme":"private-controller-token"}`
	var requests []string
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method)
		if r.Method == "PUT" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmt.Fprint(w, stored)
	})
	for _, raw := range []string{
		`{"setup/secret":"hidden"}`, `{"config/secret":"hidden"}`,
		`{"config/default-theme":"https://private.invalid"}`,
		`{"config/custom-css":"url(https://private.invalid)"}`,
		`{"config/auto-theme":true,"config/auto-theme":false}`,
		`{"config/language":"en-US"} true`, `null`, `{}`,
		`{"config/overview-card-order":"[{\"card\":\"secret\",\"card\":\"ChartsCard\",\"visible\":true}]"}`,
		strings.Repeat(" ", dashboardSettingsLimit+1), string([]byte{0xff}),
	} {
		a.in = strings.NewReader(raw)
		if r := a.uiCommand(ctx, []string{"settings", "put"}); r.State != "failed" {
			t.Fatalf("unsafe input accepted: %s", r.State)
		}
	}
	if len(requests) != 0 {
		t.Fatalf("invalid requests reached controller: %v", requests)
	}
	r := a.uiCommand(ctx, []string{"settings", "get"})
	view := r.Data.(dashboardSettingsView)
	if r.State != "verified" || view.Omitted != 3 || len(view.Settings) != 1 {
		t.Fatal("unsafe data disclosed or omission not counted")
	}
	a.in = strings.NewReader(`{"config/auto-theme":false}`)
	if r := a.uiCommand(ctx, []string{"settings", "put"}); r.Error == nil || r.Error.Code != "settings_merge_blocked" || len(requests) != 2 {
		t.Fatalf("unsafe existing object not protected: %+v, %v", r.Error, requests)
	}
	stored = `{"config/language":"zh-CN"}`
	a.in = strings.NewReader(`{"config/auto-theme":false}`)
	if r := a.uiCommand(ctx, []string{"settings", "put"}); r.State != "unknown" || r.Error.Code != "settings_write_unconfirmed" {
		t.Fatalf("unconfirmed write accepted: %+v", r.Error)
	}
}

func TestDashboardSettingsPreservesOpaqueGUIValuesAndVerifiesFullReadback(t *testing.T) {
	ctx := context.Background()
	stored := `{"config/language":"zh-CN","config/custom-css":"opaque-css","config/group-test-urls":"[{\"name\":\"private-group\",\"url\":\"https://private.example/test\"}]","config/import-settings-url":"./dashboard-local.json","config/future-number":3.25,"config/future-enabled":false,"config/speedtest-url":"http://127.0.0.1:8080/check","config/auto-import-settings":"true"}`
	expectedOpaque := []string{"opaque-css", "private-group", "private.example", "dashboard-local.json", "future-number"}
	var initial map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stored), &initial); err != nil {
		t.Fatal(err)
	}
	var writes int
	changeOpaque := false
	a := maintenanceFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/zashboard" {
			t.Fatal("unexpected storage scope")
		}
		switch r.Method {
		case "GET":
			fmt.Fprint(w, stored)
		case "PUT":
			writes++
			var got map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			for key, val := range initial {
				if key == "config/language" || key == "config/speedtest-url" {
					continue
				}
				if !dashboardRawEqual(val, got[key]) {
					t.Errorf("opaque field changed: %s", key)
				}
			}
			if changeOpaque {
				got["config/future-number"] = json.RawMessage("9.5")
			}
			raw, _ := json.Marshal(got)
			stored = string(raw)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatal("unexpected method")
		}
	})
	r := a.uiCommand(ctx, []string{"settings", "get"})
	view := r.Data.(dashboardSettingsView)
	if r.State != "verified" || view.Omitted != 6 || view.MergeBlocked != 0 || len(view.Settings) != 2 || view.Settings["config/speedtest-url"] != "http://127.0.0.1:8080/check" {
		t.Fatalf("ordinary GUI settings incorrectly blocked")
	}
	assertPrivate := func(r result) {
		t.Helper()
		data, _ := json.Marshal(r.Data)
		for _, marker := range expectedOpaque {
			if strings.Contains(string(data), marker) || strings.Contains(r.human, marker) {
				t.Fatal("opaque data was disclosed")
			}
		}
	}
	assertPrivate(r)
	a.in = strings.NewReader(`{"config/language":"en-US","config/speedtest-url":"http://test.lan:8080/generate_204"}`)
	r = a.uiCommand(ctx, []string{"settings", "put"})
	if r.State != "verified" || writes != 1 {
		t.Fatalf("opaque merge failed: %+v", r.Error)
	}
	assertPrivate(r)
	r = a.uiCommand(ctx, []string{"settings", "get"})
	assertPrivate(r)
	if r.Data.(dashboardSettingsView).Settings["config/speedtest-url"] != "http://test.lan:8080/generate_204" {
		t.Fatal("LAN test endpoint was not returned")
	}
	f := filepath.Join(t.TempDir(), "export.json")
	r = a.uiCommand(ctx, []string{"settings", "export", f})
	if r.State != "verified" {
		t.Fatal("export failed")
	}
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var exported map[string]string
	if json.Unmarshal(data, &exported) != nil || exported["config/speedtest-url"] != "http://test.lan:8080/generate_204" {
		t.Fatal("safe LAN endpoint not exported")
	}
	for _, marker := range expectedOpaque {
		if strings.Contains(string(data), marker) {
			t.Fatal("opaque data exported")
		}
	}
	for _, value := range []string{"https://user:pass@example.org/check", "file:///private", "http://:8080/check", "https://example.org/check?token=private", "https://example.org/check#secret"} {
		raw, _ := json.Marshal(map[string]string{"config/speedtest-url": value})
		a.in = strings.NewReader(string(raw))
		if r := a.uiCommand(ctx, []string{"settings", "put"}); r.State != "failed" || writes != 1 {
			t.Fatal("unsafe test endpoint accepted")
		}
	}
	changeOpaque = true
	a.in = strings.NewReader(`{"config/auto-theme":true}`)
	r = a.uiCommand(ctx, []string{"settings", "put"})
	if r.State != "unknown" || r.Error.Code != "settings_write_unconfirmed" || writes != 2 {
		t.Fatalf("opaque readback mismatch accepted: %+v", r.Error)
	}
}

func TestDashboardSettingsTestURLProjectionAndInputScope(t *testing.T) {
	for _, value := range []string{"http://localhost:8080/check", "http://192.168.1.5/generate_204", "http://[::1]:8080/check", "https://test.lan/check", "https://example.org/generate_204"} {
		raw, _ := json.Marshal(map[string]string{"config/speedtest-url": value})
		view, err := parseDashboardSettings(raw, "")
		if err != nil || view.Omitted != 0 || view.Settings["config/speedtest-url"] != value {
			t.Errorf("safe configured endpoint not round-trippable: %s", value)
		}
	}
	for _, value := range []string{"https://user:pass@example.org/check", "https://example.org/check?mode=fast", "https://example.org/check#part", "ftp://example.org/check", "http://:8080/check"} {
		raw, _ := json.Marshal(map[string]string{"config/speedtest-url": value})
		view, err := parseDashboardSettings(raw, "")
		if err != nil || view.Omitted != 1 || len(view.Settings) != 0 {
			t.Errorf("unsafe endpoint exposed: %s", value)
		}
	}
}
