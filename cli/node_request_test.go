package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestIsolatedNodeSourceDoesNotIncludeNetworkRefresh(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	raw := `secret: controller-secret
external-controller: 192.0.2.1:9999
proxy-providers:
  source:
    type: http
    path: cached.yaml
    url: https://example.invalid/subscription?token=private-token
    interval: 10
    health-check: {enable: true, url: https://example.invalid/probe}
    header: {Authorization: [Bearer secret]}
    override: {udp: true}
  other:
    type: inline
    payload: [{name: other, type: http, server: example.invalid, port: 80}]
`
	if err := os.WriteFile(config, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cache := []byte("proxies: [{name: chosen, type: http, server: 127.0.0.1, port: 80}]")
	if err := os.WriteFile(filepath.Join(dir, "cached.yaml"), cache, 0600); err != nil {
		t.Fatal(err)
	}
	source, e := selectLocalNode(context.Background(), config, "chosen", "source")
	if e != nil {
		t.Fatal(e)
	}
	if string(source.ProviderCache) != string(cache) {
		t.Fatal("wrong cached payload")
	}
	data, err := yaml.Marshal(isolatedNodeConfig(source, 12345, 12346, "random-controller", "random-proxy"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"private-token", "controller-secret", "example.invalid", "Authorization", "interval:", "other:"} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("isolated config contains %q", bad)
		}
	}
	for _, good := range []string{"type: file", "enable: false", "^chosen$", "empty-fallback: REJECT", "127.0.0.1:12346", "udp: true"} {
		if !strings.Contains(string(data), good) {
			t.Fatalf("isolated config lacks %q", good)
		}
	}
}

func TestRequestFailureKindFromTypedChain(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "deadline"},
		{&net.DNSError{Name: "private.example", Err: "private diagnostic"}, "dns"},
		{os.ErrDeadlineExceeded, "timeout"},
		{&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, "tls_certificate"},
		{x509.HostnameError{Host: "private.example"}, "tls_certificate"},
		{tls.RecordHeaderError{}, "tls"},
		{tls.AlertError(40), "tls"},
		{&net.OpError{Op: "dial", Err: errors.New("private proxy address")}, "connect"},
		{io.EOF, "eof"},
		{io.ErrUnexpectedEOF, "eof"},
		{errors.New("timeout tls EOF private-secret"), "unknown"},
	}
	for _, c := range cases {
		wrapped := &url.Error{Op: "Get", URL: "https://private.example/path?secret=private-secret", Err: c.err}
		if got := requestFailureKind(wrapped); got != c.want {
			t.Errorf("failure kind = %q, want %q", got, c.want)
		}
	}
}

func TestPinnedRequestStopsBeforeHeadersWithoutRawError(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		// Read the request and close the loopback proxy without response headers.
		_, _ = http.ReadRequest(bufio.NewReader(conn))
	}()
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"connections":[]}`)
	}))
	defer controller.Close()
	control, ce := newController(profile{ID: "fixture", Transport: "http", Endpoint: controller.URL}, time.Second)
	if ce != nil {
		t.Fatal(ce)
	}
	defer control.http.CloseIdleConnections()
	c := &localRequestCore{control: control, proxy: &url.URL{Scheme: "http", Host: listener.Addr().String(), User: url.UserPassword("private-user", "private-password")}, node: "fixture"}
	target, _ := url.Parse("http://target.invalid/private-path?secret=private-secret")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var output bytes.Buffer
	r, e := executePinnedHTTP(ctx, c, "GET", target, false, 1024, &output)
	_ = listener.Close()
	<-done
	if e == nil || e.Code != "request_failed" || e.state != "unknown" || e.exit != 4 || r.FailureKind != "eof" || r.Status != 0 || r.Requests != 1 || r.RouteEvidence != "configured_pin_verified" || output.Len() != 0 {
		t.Fatalf("unexpected failure result: %+v %+v", r, e)
	}
	serialized, err := json.Marshal(result{Operation: "network request", State: e.state, Data: r, Error: e})
	if err != nil {
		t.Fatal(err)
	}
	for _, denied := range []string{"private-user", "private-password", "private-path", "private-secret", listener.Addr().String()} {
		if bytes.Contains(serialized, []byte(denied)) {
			t.Fatal("failure exposed private request details")
		}
	}
}
