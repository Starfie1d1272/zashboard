package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

var transport = &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 2, IdleConnTimeout: 2 * time.Minute}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type healthSample struct {
	Time  string
	Delay int
}
type samples struct{ History []healthSample }
type proxy struct {
	Name, Type, Now, Fixed, TestURL string
	Provider                        string `json:"provider-name"`
	History                         []healthSample
	Extra                           map[string]samples
	All                             []string
}
type provider struct {
	Name, TestURL, UpdatedAt, VehicleType string
	Proxies                               []proxy
}
type conn struct {
	ID, Start, Rule, RulePayload string
	Chains, ProviderChains       []string
	Upload, Download             uint64
	Metadata                     map[string]json.RawMessage
}

// Decode optional metadata per field: a new or malformed optional field must not
// invalidate the entire snapshot. Only these named fields can enter history.
func observeMetadata(d Data, m map[string]json.RawMessage) {
	for _, k := range []string{"host", "sniffHost", "destinationIP", "destinationPort", "process", "processPath", "network", "type", "destinationGeoIP", "specialProxy"} {
		raw := m[k]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		if k == "destinationGeoIP" {
			var vs []string
			if json.Unmarshal(raw, &vs) == nil {
				d[k] = vs
				continue
			}
		}
		var v string
		if json.Unmarshal(raw, &v) == nil {
			put(d, k, v)
			continue
		}
		if k == "destinationPort" {
			var p uint16
			if json.Unmarshal(raw, &p) == nil {
				d[k] = fmt.Sprint(p)
			}
		}
	}
}
func get(ctx context.Context, b Backend, path string, v any) string {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, b.URL+path, nil)
	if e != nil {
		return "configuration"
	}
	if b.Secret != "" {
		req.Header.Set("Authorization", "Bearer "+b.Secret)
	}
	r, e := transport.Do(req)
	if e != nil {
		return "unreachable"
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Sprintf("http_%d", r.StatusCode)
	}
	lr := io.LimitReader(r.Body, 8<<20+1)
	body, e := io.ReadAll(lr)
	if e != nil || len(body) > 8<<20 {
		return "unreadable_or_limit"
	}
	if json.Unmarshal(body, v) != nil {
		return "invalid_json"
	}
	return ""
}
func cleanTarget(s string) string {
	u, e := url.Parse(s)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.User = nil
	u.Fragment = ""
	q := u.Query()
	for k := range q {
		n := strings.ToLower(k)
		if strings.Contains(n, "token") || strings.Contains(n, "secret") || strings.Contains(n, "passw") || strings.Contains(n, "signature") || strings.Contains(n, "credential") || n == "key" || n == "sig" || n == "auth" || n == "api_key" || n == "apikey" || strings.HasPrefix(n, "x-amz-") || strings.HasPrefix(n, "x-goog-") {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
func put(d Data, k, s string) {
	if s != "" {
		d[k] = s
	}
}
func (h *history) proxy(out *[]row, p proxy, providerName, ts string) {
	name := p.Name
	if name == "" {
		return
	}
	if p.All != nil {
		d := Data{"group": name, "type": p.Type, "members": p.All}
		put(d, "now", p.Now)
		put(d, "fixed", p.Fixed)
		h.state(out, "group", "group:"+name, ts, d)
	}
	sample := func(raw string, s healthSample) {
		at, e := date(s.Time)
		if e != nil || s.Delay < 0 {
			return
		}
		t, _ := time.Parse(time.RFC3339Nano, ts)
		if at < timestamp(t.Add(-7*24*time.Hour)) {
			return
		}
		d := Data{"node": name, "delayMs": s.Delay, "success": s.Delay > 0}
		put(d, "provider", providerName)
		target := cleanTarget(raw)
		put(d, "target", target)
		key := string(encoded([]string{name, providerName, target}))
		v := h.event("health", at, ts, key, d)
		if !h.has(v) {
			cut := h.healthFloors[v.Key]
			if cut == "" {
				cut = h.oldestDropped
			}
			if cut != "" && at <= cut {
				// Preserve the observed late sample and its stable ID; we
				// cannot tell whether its original event was already rolled
				// up, so never count it as another unique archived result.
				v.Data["retentionUncertain"] = true
				h.lateHealth++
			}
			*out = append(*out, v)
		}
	}
	attributed := map[healthSample]bool{}
	for target, history := range p.Extra {
		for _, s := range history.History {
			if cleanTarget(target) != "" {
				attributed[s] = true
			}
			sample(target, s)
		}
	}
	for _, s := range p.History {
		if !attributed[s] {
			sample(p.TestURL, s)
		}
	}
}
func (h *history) poll(ctx context.Context, b Backend) {
	var ver struct {
		Version       string
		Meta, Premium bool
	}
	var groups struct{ Proxies map[string]proxy }
	var providers struct{ Providers map[string]provider }
	var conns struct{ Connections []conn }
	outcomes := map[string]string{"version": get(ctx, b, "/version", &ver), "proxies": get(ctx, b, "/proxies", &groups), "providers": get(ctx, b, "/providers/proxies", &providers)}
	if b.Connections {
		outcomes["connections"] = get(ctx, b, "/connections", &conns)
	}
	ts := now() // receipt watermark: never timestamp a response before it arrived
	if outcomes["version"] == "" && ver.Version == "" {
		outcomes["version"] = "missing_version"
	}
	if outcomes["proxies"] == "" && groups.Proxies == nil {
		outcomes["proxies"] = "missing_proxies"
	}
	if outcomes["providers"] == "" && providers.Providers == nil {
		outcomes["providers"] = "missing_providers"
	}
	if b.Connections && outcomes["connections"] == "" && conns.Connections == nil {
		outcomes["connections"] = "missing_connections"
	}
	h.Lock()
	defer h.Unlock()
	var out []row
	for _, s := range []string{"version", "proxies", "providers", "connections"} {
		why := outcomes[s]
		if s == "connections" && !b.Connections {
			h.setStream(&out, s, "disabled", "not_authorized", ts)
		} else if why != "" {
			h.setStream(&out, s, "error", why, ts)
		} else {
			h.setStream(&out, s, "ok", "", ts)
		}
	}
	if outcomes["version"] == "" {
		h.state(&out, "controller", "version", ts, Data{"version": ver.Version, "meta": ver.Meta, "premium": ver.Premium})
	}
	owner := map[string]string{}
	if outcomes["providers"] == "" {
		present := map[string]bool{}
		for n := range providers.Providers {
			present[redactString(n, h.secrets)] = true
		}
		for _, previous := range h.last {
			if previous.Kind != "provider" || previous.Data["present"] == false {
				continue
			}
			name, _ := previous.Data["provider"].(string)
			if !present[name] {
				h.state(&out, "provider", "provider:"+name, ts, Data{"provider": name, "present": false})
			}
		}
		for n, p := range providers.Providers {
			members := make([]string, 0, len(p.Proxies))
			for _, v := range p.Proxies {
				if v.Name != "" {
					members = append(members, v.Name)
				}
			}
			sort.Strings(members)
			d := Data{"present": true, "provider": n, "nodes": len(p.Proxies), "members": members}
			put(d, "updatedAt", p.UpdatedAt)
			put(d, "vehicleType", p.VehicleType)
			put(d, "target", cleanTarget(p.TestURL))
			h.state(&out, "provider", "provider:"+n, ts, d)
			for _, v := range p.Proxies {
				if v.Name == "" {
					continue
				}
				if old, exists := owner[v.Name]; !exists {
					owner[v.Name] = n
				} else if old != n {
					owner[v.Name] = ""
				}
				h.proxy(&out, v, n, ts)
			}
		}
	}
	if outcomes["proxies"] == "" {
		for name, p := range groups.Proxies {
			if p.Name == "" {
				p.Name = name
			}
			o := p.Provider
			if o == "" {
				o = owner[p.Name]
			}
			h.proxy(&out, p, o, ts)
		}
	}
	if b.Connections && outcomes["connections"] == "" {
		active := map[string]bool{}
		for _, c := range conns.Connections {
			if c.ID != "" {
				active["k:"+digest("conn:"+c.ID)] = true
			}
		}
		for key, v := range h.last {
			if v.Kind == "connection" && !active[key] {
				delete(h.last, key)
			}
		}
		for _, c := range conns.Connections {
			if c.ID == "" {
				continue
			}
			d := Data{"connectionId": c.ID, "chains": c.Chains, "upload": c.Upload, "download": c.Download}
			observeMetadata(d, c.Metadata)
			put(d, "start", c.Start)
			put(d, "rule", c.Rule)
			put(d, "rulePayload", c.RulePayload)
			if c.ProviderChains != nil {
				d["providerChains"] = c.ProviderChains
			}
			key := "conn:" + c.ID
			p, ok := h.last["k:"+digest(key)]
			if ok && string(encoded(p.Data["chains"])) == string(encoded(c.Chains)) {
				t, _ := time.Parse(time.RFC3339Nano, p.Observed)
				current, _ := time.Parse(time.RFC3339Nano, ts)
				// Observe metadata/route changes immediately; traffic-counter-only
				// updates retain the existing five-minute coalescing contract.
				oldMeta, newMeta := Data{}, Data{}
				for k, v := range p.Data {
					if k != "upload" && k != "download" {
						oldMeta[k] = v
					}
				}
				for k, v := range d {
					if k != "upload" && k != "download" {
						newMeta[k] = v
					}
				}
				if current.Sub(t) < 5*time.Minute && equalData(oldMeta, redact(newMeta, h.secrets)) {
					continue
				}
			}
			h.state(&out, "connection", key, ts, d)
		}
	}
	if h.lateHealth > 0 {
		h.setStream(&out, "health-retention", "partial", "archived_series_replay_uncertain", ts)
		h.lateHealth = 0
	} else if h.streams["health-retention"].State == "partial" {
		h.setStream(&out, "health-retention", "ok", "", ts)
	}
	h.pollAt = ts
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	h.storageError = h.commit(out, ts) != nil
}
func (h *history) run(ctx context.Context, b Backend, seconds int) {
	h.Lock()
	var out []row
	ts := now()
	for _, s := range []string{"version", "proxies", "providers", "connections"} {
		d := Data{"stream": s, "state": "unknown", "reason": "recorder_started"}
		if old, ok := h.streams[s]; ok && old.At != "" {
			d["lastConfirmedAt"] = old.At
		}
		out = append(out, h.event("coverage", ts, ts, "coverage:"+s, d))
	}
	h.storageError = h.commit(out, ts) != nil
	h.Unlock()
	for {
		h.poll(ctx, b)
		timer := time.NewTimer(time.Duration(seconds) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
