package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
