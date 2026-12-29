package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type diagnosticTestTransport func(*http.Request) (*http.Response, error)

func (f diagnosticTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHostDiagnosticsPublicHTTPFixture(t *testing.T) {
	var mu sync.Mutex
	requested := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected method or Controller auth")
		}
		if r.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("unbounded cache semantics")
		}
		host := r.Header.Get("X-Fixture-Source")
		mu.Lock()
		requested[host]++
		mu.Unlock()
		switch host {
		case "myip.ipip.net":
			if r.URL.Path != "/json" {
				t.Error("wrong ipip endpoint")
			}
			fmt.Fprint(w, `{"ret":"ok","data":{"ip":"203.0.113.1","location":["China","Region","City","ISP"]}}`)
		case "api.ip.sb":
			if r.URL.Path != "/geoip" {
				t.Error("wrong ipsb endpoint")
			}
			fmt.Fprint(w, `{"ip":"203.0.113.2","country":"Japan","asn":0,"latitude":0,"organization":"ISP","unexpectedSecret":"never-print"}`)
		case "ipwho.is":
			fmt.Fprint(w, `{"success":true,"ip":"2001:db8::1","connection":{"asn":64500,"org":"Provider"},"country":"Country"}`)
		case "api.ipapi.is":
			fmt.Fprint(w, `{"ip":"2001:db8::1","location":{"country":"Country","latitude":0,"longitude":0},"asn":{"asn":64500,"org":"Provider"}}`)
		case "apps.bdimg.com", "github.githubassets.com", "www.cloudflare.com", "yt3.ggpht.com":
			if r.URL.Path != "/favicon.ico" || r.URL.Query().Get("_") == "" {
				t.Error("unexpected latency route")
			}
			switch host {
			case "github.githubassets.com":
				w.WriteHeader(503)
			case "yt3.ggpht.com":
				return
			default:
				fmt.Fprint(w, "synthetic body")
			}
		default:
			t.Errorf("unexpected public route: %s", host)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	fixture, _ := url.Parse(server.URL)
	client := newDiagnosticClient(time.Second)
	defer client.CloseIdleConnections()
	original := client.Transport
	client.Transport = diagnosticTestTransport(func(req *http.Request) (*http.Response, error) {
		// Rewrite only in tests: verify the real request through an HTTP fixture.
		r := req.Clone(req.Context())
		u := *req.URL
		r.Header.Set("X-Fixture-Source", u.Host)
		u.Scheme, u.Host = fixture.Scheme, fixture.Host
		r.URL = &u
		return original.RoundTrip(r)
	})
	names, _ := selectedNetworkNames("ip", nil)
	r := runNetworkDiagnostics(context.Background(), client, "ip", names)
	d := r.Data.(map[string]any)
	reads := d["results"].([]networkReading)
	if r.State != "verified" || d["comparison"] != "different" || d["scope"] != "cli-host" || len(reads) != 2 || reads[0].IP.IP != "203.0.113.1" || reads[1].IP.IP != "203.0.113.2" || reads[1].IP.ASN == nil || *reads[1].IP.ASN != 0 || reads[1].IP.Latitude == nil || *reads[1].IP.Latitude != 0 {
		t.Fatalf("unexpected dual IP evidence: %+v", r)
	}
	blob, _ := json.Marshal(d)
	if strings.Contains(string(blob), "never-print") {
		t.Fatal("unknown response field escaped output")
	}
	names, _ = selectedNetworkNames("ip", []string{"ipwho.is", "ipapi.is"})
	r = runNetworkDiagnostics(context.Background(), client, "ip", names)
	d = r.Data.(map[string]any)
	reads = d["results"].([]networkReading)
	if r.State != "verified" || d["comparison"] != "same" || reads[1].IP.ASN == nil || *reads[1].IP.ASN != 64500 {
		t.Fatal("IPv6/nested service comparison failed")
	}
	names, _ = selectedNetworkNames("latency", nil)
	r = runNetworkDiagnostics(context.Background(), client, "latency", names)
	d = r.Data.(map[string]any)
	reads = d["results"].([]networkReading)
	if r.State != "partial" || r.Error.exit != 4 || d["successful"] != 2 || len(reads) != 4 || reads[0].ElapsedMS == nil || reads[2].HTTPStatus != 503 || reads[2].State != "failed" || reads[3].State != "unknown" {
		t.Fatalf("lost mixed actual HTTP results: %+v", r)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) != 8 {
		t.Fatalf("unexpected external scope: %v", requested)
	}
	for k, n := range requested {
		if n != 1 {
			t.Fatalf("non-single request to %s: %d", k, n)
		}
	}
	if _, ok := selectedNetworkNames("ip", []string{"ip.sb", "ip.sb"}); ok {
		t.Fatal("duplicate IP service accepted")
	}
	if _, ok := selectedNetworkNames("latency", []string{"https://arbitrary.invalid"}); ok {
		t.Fatal("arbitrary probe target accepted")
	}
	if _, ok := parsePublicIP("ip.sb", []byte(`{"ip":"::ffff:127.0.0.1"}`)); ok {
		t.Fatal("non-public address accepted")
	}
}

func TestOfficialUpdateEvidenceFromPinnedReleaseShapes(t *testing.T) {
	for _, tc := range []struct {
		v                       controllerVersion
		family, channel, source string
	}{
		{controllerVersion{Version: "v1.19.36", Meta: true}, "mihomo", "stable", stableCoreReleaseURL},
		{controllerVersion{Version: "alpha-399800c", Meta: true}, "mihomo", "alpha", alphaCoreReleaseURL},
		{controllerVersion{Version: "alpha-smart-15d3fbb6", Meta: true}, "mihomo-smart", "smart-alpha", smartCoreReleaseURL},
		{controllerVersion{Version: "alpha-399800c", Meta: false}, "unknown", "", ""},
		{controllerVersion{Version: "fork-v1.19.36", Meta: true}, "mihomo", "", ""},
		{controllerVersion{Version: "alpha-unrecognized", Meta: true}, "mihomo", "", ""},
	} {
		f, c, s := coreUpdateSource(tc.v)
		if f != tc.family || c != tc.channel || s != tc.source {
			t.Fatalf("incorrect official source for %s: %s %s %s", tc.v.Version, f, c, s)
		}
	}
	for _, tc := range []struct {
		current, channel, body, want, latest string
		available                            *bool
	}{
		{"v1.19.9", "stable", `{"tag_name":"v1.19.36","draft":false,"prerelease":false}`, "update-available", "v1.19.36", boolPtr(true)},
		{"1.20.0", "stable", `{"tag_name":"v1.19.36","draft":false,"prerelease":false}`, "ahead-of-release", "v1.19.36", boolPtr(false)},
		{"3.3.0", "stable", `{"tag_name":"v3.3.0","draft":false,"prerelease":false}`, "same-version", "v3.3.0", boolPtr(false)},
		{"alpha-399800c", "alpha", `{"tag_name":"Prerelease-Alpha","draft":false,"prerelease":true,"assets":[{"name":"mihomo-linux-amd64-alpha-399800c.gz"},{"name":"mihomo-windows-amd64-alpha-399800c7.zip"}]}`, "same-build", "alpha-399800c7", boolPtr(false)},
		{"alpha-smart-15d3fbb6", "smart-alpha", `{"tag_name":"Prerelease-Alpha","draft":false,"prerelease":true,"assets":[{"name":"mihomo-linux-amd64-alpha-smart-1234567.gz"},{"name":"mihomo-windows-amd64-alpha-smart-1234567.zip"}]}`, "different-build", "alpha-smart-1234567", nil},
		{"alpha-399800c", "alpha", `{"tag_name":"Prerelease-Alpha","draft":false,"prerelease":true,"assets":[{"name":"mihomo-linux-amd64-alpha-399800c.gz"},{"name":"mihomo-windows-amd64-alpha-1234567.zip"}]}`, "unknown", "", nil},
		{"alpha-smart-15d3fbb", "smart-alpha", `{"tag_name":"Prerelease-Alpha","draft":false,"prerelease":true,"assets":[{"name":"mihomo-linux-amd64-alpha-399800c.gz"}]}`, "unknown", "", nil},
		{"v1.19.36", "stable", `{"tag_name":"v999.1.2","draft":true,"prerelease":false}`, "unknown", "", nil},
		{"v1.19.36", "stable", `{"tag_name":"v999.1.2"}`, "unknown", "", nil},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.Header.Get("Authorization") != "" {
				t.Error("unexpected external write/auth")
			}
			fmt.Fprint(w, tc.body)
		}))
		client := newDiagnosticClient(time.Second)
		r := checkPublishedRelease(context.Background(), client, server.URL, updateReading{Current: tc.current, Channel: tc.channel})
		client.CloseIdleConnections()
		server.Close()
		if r.Comparison != tc.want || r.Latest != tc.latest || !sameBool(r.Available, tc.available) {
			t.Errorf("%s: unexpected comparison %+v", tc.current, r)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "rate limited", 403) }))
	defer server.Close()
	c := newDiagnosticClient(time.Second)
	defer c.CloseIdleConnections()
	r := checkPublishedRelease(context.Background(), c, server.URL, updateReading{Current: "1.0.0", Channel: "stable"})
	if r.Comparison != "unknown" || r.Release.HTTPStatus != 403 || r.Available != nil {
		t.Fatal("release failure converted to update")
	}
}
func boolPtr(v bool) *bool     { return &v }
func sameBool(a, b *bool) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func TestPublicDiagnosticReadBoundsAndNoRedirectReplay(t *testing.T) {
	redirected := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/too-large":
			fmt.Fprint(w, "12345")
		case "/redirect":
			http.Redirect(w, r, "/destination", http.StatusFound)
		case "/destination":
			redirected = true
			fmt.Fprint(w, "unexpected")
		case "/slow":
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	c := newDiagnosticClient(50 * time.Millisecond)
	defer c.CloseIdleConnections()
	for _, tc := range []struct{ path, state, code string }{
		{"/too-large", "unknown", "response_limit"},
		{"/redirect", "failed", "http_status"},
		{"/slow", "unknown", "timeout"},
	} {
		r, _ := externalGET(context.Background(), c, server.URL+tc.path, server.URL+tc.path, 4, "application/json")
		if r.State != tc.state || r.Error != tc.code {
			t.Fatalf("%s: %+v", tc.path, r)
		}
	}
	if redirected {
		t.Fatal("public diagnostic silently fetched redirect destination")
	}
}
