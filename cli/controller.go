package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
)

const bodyLimit = 8 << 20

type controllerClient struct {
	endpoint          *url.URL
	token             string
	http              *http.Client
	discoveredVersion *controllerVersion
}

func newController(p profile, timeout time.Duration) (*controllerClient, *commandError) {
	endpoint := &url.URL{Scheme: "http", Host: "controller"}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if p.Transport == "http" {
		endpoint, _ = url.Parse(p.Endpoint)
	} else {
		dial, e := localDial(p)
		if e != nil {
			return nil, e
		}
		tr.DialContext = dial
	}
	var token string
	if p.TokenEnv != "" {
		token = os.Getenv(p.TokenEnv)
		if token == "" {
			return nil, failure("credential_missing", "Set the environment variable named by this profile’s tokenEnv field")
		}
		if len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return nil, failure("credential_invalid", "Controller credential must contain printable non-space ASCII characters")
		}
	}
	return &controllerClient{endpoint: endpoint, token: token, http: &http.Client{Transport: tr, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *controllerClient) request(ctx context.Context, method string, segments []string, query url.Values, body any, dst any) *commandError {
	u := *c.endpoint
	path, escaped := strings.TrimRight(u.Path, "/"), strings.TrimRight(u.EscapedPath(), "/")
	for _, s := range segments {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "\x00\r\n") {
			return usage("Invalid Controller path segment")
		}
		path += "/" + s
		escaped += "/" + url.PathEscape(s)
	}
	if path == "" {
		path = "/"
		escaped = "/"
	}
	u.Path, u.RawPath, u.RawQuery = path, escaped, query.Encode()
	var content io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return failure("invalid_request", "Could not encode the Controller request")
		}
		content = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), content)
	if err != nil {
		return failure("invalid_request", "Could not create the Controller request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {

		var n net.Error
		if errors.Is(err, context.Canceled) {
			return requestUnknown(method, "cancelled", "Controller request was cancelled")
		}
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &n) && n.Timeout()) {
			return requestUnknown(method, "timeout", "Controller request timed out; verify the selected profile and Controller")
		}
		return requestUnknown(method, "transport", "Cannot reach the Controller with this profile; verify address, transport and TLS")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e *commandError
		switch resp.StatusCode {
		case 401, 403:
			e = failure("unauthorized", "Controller rejected authentication; verify the selected profile credential")
		case 404:
			e = failure("not_found", "Controller route or requested resource was not found")
		case 405:
			e = failure("method_not_allowed", "Controller does not allow this method")
		default:
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				e = failure("redirect", "Controller returned a redirect; configure its final address explicitly")
			} else {
				if resp.StatusCode >= 500 && !oneOf(method, http.MethodGet, http.MethodHead) {
					e = requestUnknown(method, "mutation_unconfirmed", fmt.Sprintf("Controller returned HTTP %d", resp.StatusCode))
				} else {
					e = failure("controller_http_error", fmt.Sprintf("Controller returned HTTP %d", resp.StatusCode))
				}
			}
		}
		e.HTTPStatus = resp.StatusCode
		// Only known probe routes need to distinguish a real measurement failure
		// from an arbitrary gateway 503/504. Never preserve or print the raw body.
		if method == http.MethodGet && (resp.StatusCode == 503 || resp.StatusCode == 504) {
			nodeProbe := (len(segments) == 3 && segments[0] == "proxies" && segments[2] == "delay") ||
				(len(segments) == 5 && segments[0] == "providers" && segments[1] == "proxies" && segments[4] == "healthcheck")
			groupProbe := len(segments) == 3 && segments[0] == "group" && segments[2] == "delay"
			if nodeProbe || groupProbe {
				var payload struct {
					Message string `json:"message"`
				}
				if b, readErr := io.ReadAll(io.LimitReader(resp.Body, 4097)); readErr == nil && len(b) <= 4096 && json.Unmarshal(b, &payload) == nil {
					switch {
					case nodeProbe && resp.StatusCode == 503 && payload.Message == "An error occurred in the delay test",
						nodeProbe && resp.StatusCode == 504 && payload.Message == "Timeout":
						e.probeReply = "node_failure"
					case groupProbe && resp.StatusCode == 504 && payload.Message == "get delay: all proxies timeout":
						e.probeReply = "group_no_samples"
					}
				}
			}
		}
		return e
	}
	if dst == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil || len(data) > bodyLimit || json.Unmarshal(data, dst) != nil {
		return requestUnknown(method, "invalid_response", "Controller response was unreadable or did not match the expected shape")
	}
	return nil
}

func requestUnknown(method, code, message string) *commandError {
	if !oneOf(method, http.MethodGet, http.MethodHead) {
		message += "; the write may have taken effect. Inspect state before retrying"
	}
	return unknown(code, message)
}

type controllerVersion struct {
	Version string `json:"version"`
	Meta    bool   `json:"meta"`
	Smart   bool   `json:"smart"`
}

func (v controllerVersion) family() string {
	// The official Smart fork also identifies itself in the /version string
	// without setting a separate JSON smart flag. This does not prove feature availability.
	if v.Smart || strings.HasPrefix(strings.ToLower(v.Version), "alpha-smart-") {
		return "mihomo-smart"
	}
	if v.Meta {
		return "mihomo"
	}
	return "unknown"
}

type readEvidence struct {
	Method string `json:"method"`
	Route  string `json:"route"`
	State  string `json:"state"`
}

func (c *controllerClient) readVersion(ctx context.Context) (controllerVersion, *commandError) {
	var version controllerVersion
	e := c.request(ctx, http.MethodGet, []string{"version"}, nil, nil, &version)
	if e == nil && (version.Version == "" || len(version.Version) > 128 || strings.IndexFunc(version.Version, unicode.IsControl) >= 0 || (c.token != "" && strings.Contains(version.Version, c.token))) {
		e = unknown("invalid_version", "Controller did not supply usable version evidence")
	}
	return version, e
}

func (a *application) observe(ctx context.Context, op string) result {
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	var version controllerVersion
	if c.discoveredVersion != nil {
		version = *c.discoveredVersion
	} else {
		version, e = c.readVersion(ctx)
	}
	if e != nil {
		return failed(op, p.ID, e)
	}
	ev := []readEvidence{{"GET", "/version", "verified"}}
	if op == "status" {
		r := verified(op, p.ID, map[string]any{"reachable": true, "version": version.Version, "family": version.family()}, fmt.Sprintf("%s: reachable, %s %s", p.ID, version.family(), version.Version))
		r.Evidence = ev
		return r
	}
	// Capabilities describe verified API reads, never inferred mutation safety.
	var identity struct {
		Hello string `json:"hello"`
	}
	rootState := "unknown"
	if e = c.request(ctx, http.MethodGet, nil, nil, nil, &identity); e == nil && identity.Hello != "" {
		rootState = "verified"
	} else if e != nil && (e.HTTPStatus == http.StatusNotFound || e.HTTPStatus == http.StatusMethodNotAllowed) {
		rootState = "unsupported"
	}
	ev = append(ev, readEvidence{"GET", "/", rootState})
	// Discovery is intentionally bounded. A version or root response says nothing
	// about another route, a named resource, or the safety of a mutation/probe.
	// Domain entries enumerate the Controller-facing operations, not local CLI,
	// UI serving/export or the independent Recorder service.
	domains := map[string]map[string]string{
		"status":      {"read": "verified"},
		"groups":      {"read": "unknown", "write": "unknown"},
		"nodes":       {"read": "unknown"},
		"test":        {"probe": "unknown"},
		"providers":   {"read": "unknown", "write": "unknown", "probe": "unknown"},
		"rules":       {"read": "unknown", "write": "unknown"},
		"connections": {"read": "unknown", "write": "unknown"},
		"traffic":     {"read": "unknown"},
		"memory":      {"read": "unknown"},
		"logs":        {"read": "unknown"},
		"config":      {"read": "unknown", "write": "unknown"},
		"dns":         {"probe": "unknown"},
		"cache":       {"write": "unknown"},
		"geo":         {"write": "unknown"},
		"core":        {"write": "unknown"},
		"ui":          {"write": "unknown"},
		"smart":       {"read": "unknown", "write": "unknown"},
	}
	data := map[string]any{"version": version.Version, "family": version.family(), "reads": ev, "writes": "unknown",
		"scope": "controller", "discovery": "version-and-root-only", "domains": domains}
	r := verified(op, p.ID, data, fmt.Sprintf("%s: version read verified; Controller root %s; all other Controller domains unprobed (unknown)", p.ID, rootState))
	r.Evidence = ev
	return r
}
