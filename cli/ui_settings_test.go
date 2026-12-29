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
