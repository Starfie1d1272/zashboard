package main

import (
	"context"
	"crypto/md5" // Mihomo uses MD5(URL) as the *cache filename*, not authentication.
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const nodeSourceLimit = 32 << 20
const requestGroupName = "ZASHBOARD-REQUEST-PIN"

type sourceConfig = map[string]any

func mapField(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}
func stringField(m map[string]any, key string) string { v, _ := m[key].(string); return v }

func readBoundedLocal(path string, limit int64) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("source is not a bounded regular file")
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, errors.New("source unreadable or exceeds byte limit")
	}
	return b, nil
}

func nativeRequestPaths(config, binary string) (string, string, *commandError) {
	home, _ := os.UserHomeDir()
	var configs, binaries []string
	switch runtime.GOOS {
	case "darwin":
		configs = []string{"/Library/Application Support/mihomo/config.yaml", filepath.Join(home, ".config", "mihomo", "config.yaml"), "/usr/local/etc/mihomo/config.yaml", "/opt/homebrew/etc/mihomo/config.yaml"}
		binaries = []string{"/usr/local/bin/mihomo", "/usr/local/bin/mihomo-smart", "/opt/homebrew/bin/mihomo", "/opt/homebrew/bin/mihomo-smart"}
	case "windows":
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		configs = []string{filepath.Join(base, "Mihomo", "config.yaml"), filepath.Join(home, ".config", "mihomo", "config.yaml")}
		binaries = []string{filepath.Join(base, "Mihomo", "mihomo.exe"), filepath.Join(base, "Mihomo", "mihomo-smart.exe")}
	default:
		configs = []string{"/etc/mihomo/config.yaml", filepath.Join(home, ".config", "mihomo", "config.yaml"), "/usr/local/etc/mihomo/config.yaml"}
		binaries = []string{"/usr/local/bin/mihomo", "/usr/local/bin/mihomo-smart", "/usr/bin/mihomo", "/usr/bin/mihomo-smart"}
	}
	locate := func(given string, candidates []string) (string, error) {
		if given != "" {
			p, e := filepath.Abs(given)
			if e != nil {
				return "", e
			}
			st, e := os.Stat(p)
			if e != nil || !st.Mode().IsRegular() {
				return "", errors.New("source unavailable")
			}
			return p, nil
		}
		for _, p := range candidates {
			if st, e := os.Stat(p); e == nil && st.Mode().IsRegular() {
				return p, nil
			}
		}
		return "", os.ErrNotExist
	}
	p, e := locate(config, configs)
	if e != nil {
		return "", "", unsupported("No readable local Mihomo Native configuration was found; run on the device with the installed core or supply --config. Controller API permission alone does not expose node credentials.")
	}
	b, e := locate(binary, binaries)
	if e != nil {
		return "", "", unsupported("No local Mihomo executable was found; supply --mihomo pointing to the authorized installed executable")
	}
	return p, b, nil
}

type selectedNodeSource struct {
	Node           string
	Provider       string
	Proxy          map[string]any
	ProviderConfig map[string]any
	ProviderCache  []byte
}

// Source is the installed Native config on the CLI device, not a remote or
// active profile. Only a loopback Controller address from that config may be
// queried to disambiguate cached provider memberships. No credential leaves it.
func matchingLocalProviders(ctx context.Context, cfg sourceConfig, node string) ([]string, bool) {
	host, port, e := net.SplitHostPort(stringField(cfg, "external-controller"))
	if e != nil || port == "" {
		return nil, false
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, false
	}
	p := profile{ID: "node-request-local-source", Endpoint: "http://" + net.JoinHostPort(host, port), Transport: "http"}
	client, err := newController(p, 2*time.Second)
	if err != nil {
		return nil, false
	}
	defer client.http.CloseIdleConnections()
	secret := stringField(cfg, "secret")
	if strings.ContainsAny(secret, "\r\n") {
		return nil, false
	}
	client.token = secret
	var response struct {
		Providers map[string]struct {
			Proxies []struct {
				Name string `json:"name"`
			} `json:"proxies"`
		} `json:"providers"`
	}
	if client.request(ctx, http.MethodGet, []string{"providers", "proxies"}, nil, nil, &response) != nil {
		return nil, false
	}
	var matches []string
	definitions := mapField(cfg, "proxy-providers")
	for provider, entry := range response.Providers {
		if _, exists := definitions[provider]; !exists {
			continue
		}
		for _, p := range entry.Proxies {
			if p.Name == node {
				matches = append(matches, provider)
				break
			}
		}
	}
	return matches, true
}

func selectLocalNode(ctx context.Context, config, node, provider string) (selectedNodeSource, *commandError) {
	out := selectedNodeSource{Node: node}
	raw, e := readBoundedLocal(config, nodeSourceLimit)
	if e != nil {
		return out, failure("config_unavailable", "Cannot read the authorized local Mihomo configuration; verify owner read permission")
	}
	var cfg sourceConfig
	if yaml.Unmarshal(raw, &cfg) != nil || cfg == nil {
		return out, failure("config_invalid", "Local Mihomo configuration could not be decoded")
	}
	list, _ := cfg["proxies"].([]any)
	if provider == "" {
		for _, item := range list {
			p, _ := item.(map[string]any)
			if stringField(p, "name") != node {
				continue
			}
			if out.Proxy != nil {
				return out, unknown("ambiguous_node", "More than one configured node has this name")
			}
			if stringField(p, "dialer-proxy") != "" {
				return out, unsupported("This local node depends on another dialer-proxy. A standalone request cannot safely infer its configured chain.")
			}
			out.Proxy = p
		}
		if out.Proxy != nil {
			return out, nil
		}
	}
	definitions := mapField(cfg, "proxy-providers")
	if provider == "" {
		matches, observed := matchingLocalProviders(ctx, cfg, node)
		if len(matches) == 1 {
			provider = matches[0]
		} else if len(matches) > 1 {
			return out, unknown("ambiguous_node", "Several providers report that name; select --provider explicitly")
		} else if !observed && len(definitions) == 1 {
			for k := range definitions {
				provider = k
			}
		} else {
			return out, unknown("provider_unresolved", "Cannot identify this cached node from the local Controller. Use the exact effective member name from zashboard providers proxies show PROVIDER and supply --provider (no provider refresh will be made)")
		}
	}
	p, _ := definitions[provider].(map[string]any)
	if p == nil {
		return out, unknown("provider_not_found", "Provider is not present in this local configuration")
	}
	override := mapField(p, "override")
	if stringField(p, "dialer-proxy") != "" || stringField(override, "dialer-proxy") != "" {
		return out, unsupported("This provider depends on another dialer-proxy. A standalone request cannot safely infer its configured chain.")
	}
	// Copy only the cached selected provider and effective parsing options. All
	// URLs, transport/fetch options, update interval and healthchecks are omitted.
	peer := map[string]any{"health-check": map[string]any{"enable": false}}
	for _, key := range []string{"filter", "exclude-filter", "exclude-type", "override", "age-secret-key"} {
		if v, ok := p[key]; ok {
			peer[key] = v
		}
	}
	switch stringField(p, "type") {
	case "inline":
		if _, ok := p["payload"]; !ok {
			return out, unknown("provider_cache_missing", "Inline provider has no local payload")
		}
		peer["type"] = "inline"
		peer["payload"] = p["payload"]
	case "http", "file":
		path := stringField(p, "path")
		if path == "" && stringField(p, "type") == "http" {
			if u := stringField(p, "url"); u != "" {
				h := md5.Sum([]byte(u))
				path = filepath.Join("proxies", hex.EncodeToString(h[:]))
			}
		}
		if path == "" {
			return out, unknown("provider_cache_missing", "Provider has no identifiable cached file")
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(config), path)
		}
		cache, e := readBoundedLocal(path, nodeSourceLimit)
		if e != nil {
			return out, unknown("provider_cache_missing", "Selected provider's local cache is unavailable; refresh it explicitly through the original manager before retrying")
		}
		out.ProviderCache = cache
		peer["type"] = "file"
		peer["path"] = "provider-cache"
	default:
		return out, unsupported("The selected provider type has no supported local cache source")
	}
	out.Provider = provider
	out.ProviderConfig = peer
	return out, nil
}

func isolatedNodeConfig(source selectedNodeSource, proxyPort, controllerPort int, secret, auth string) map[string]any {
	group := map[string]any{"name": requestGroupName, "type": "select", "empty-fallback": "REJECT"}
	cfg := map[string]any{
		"mixed-port": proxyPort, "allow-lan": false, "bind-address": "127.0.0.1", "mode": "rule",
		"external-controller": net.JoinHostPort("127.0.0.1", intString(controllerPort)), "secret": secret,
		"log-level": "error", "ipv6": false, "authentication": []string{auth}, "skip-auth-prefixes": []string{},
		"tun": map[string]any{"enable": false}, "dns": map[string]any{"enable": false},
		"profile":      map[string]any{"store-selected": false, "store-fake-ip": false},
		"proxy-groups": []any{group}, "rules": []string{"MATCH," + requestGroupName},
	}
	if source.Provider != "" && source.ProviderConfig != nil {
		cfg["proxy-providers"] = map[string]any{"request-provider": source.ProviderConfig}
		group["use"] = []string{"request-provider"}
		group["filter"] = "^" + regexp.QuoteMeta(source.Node) + "$"
	} else {
		cfg["proxies"] = []any{source.Proxy}
		group["proxies"] = []string{source.Node}
	}
	return cfg
}
func intString(n int) string { b, _ := json.Marshal(n); return string(b) }
