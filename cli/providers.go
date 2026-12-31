package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
)

const providersHelp = `zashboard providers proxies list
zashboard providers proxies show PROVIDER [NODE]
zashboard providers proxies update (PROVIDER [PROVIDER...] | --all)
zashboard providers proxies healthcheck PROVIDER
zashboard providers rules list
zashboard providers rules update (PROVIDER [PROVIDER...] | --all)

Update reads back provider state. Healthcheck may probe every member of the named
provider and uses its Controller configuration; no implicit all-provider probe.
Batch updates require explicit names or --all (proxy --all skips default/Compatible),
run up to three requests concurrently, preserve per-item readback and never retry.`

// Mihomo Stable, Alpha, and Smart serialize these as signed int64 fields.
// A pointer keeps absent (unknown) distinct from an explicitly reported value.
type subscriptionInfo struct {
	Upload   *int64 `json:"Upload,omitempty"`
	Download *int64 `json:"Download,omitempty"`
	Total    *int64 `json:"Total,omitempty"`
	Expire   *int64 `json:"Expire,omitempty"`
}

type subscriptionView struct {
	subscriptionInfo
	UsedBytes      *int64     `json:"usedBytes,omitempty"`
	RemainingBytes *int64     `json:"remainingBytes,omitempty"`
	QuotaState     string     `json:"quotaState"`
	ExpiryState    string     `json:"expiryState"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
}

func (s *subscriptionInfo) view(now time.Time) *subscriptionView {
	if s == nil {
		return nil
	}
	v := &subscriptionView{subscriptionInfo: *s, QuotaState: "unknown", ExpiryState: "unknown"}
	if s.Upload != nil && s.Download != nil && *s.Upload >= 0 && *s.Download >= 0 && *s.Upload <= math.MaxInt64-*s.Download {
		used := *s.Upload + *s.Download
		v.UsedBytes = &used
		if s.Total != nil && *s.Total > 0 {
			remaining := max(0, *s.Total-used)
			v.RemainingBytes = &remaining
			v.QuotaState = "available"
			if remaining == 0 {
				v.QuotaState = "exhausted"
			}
		}
	}
	// The upstream provider header parser initializes missing fields to zero.
	// Zero therefore cannot prove an unlimited subscription. Negative or invalid
	// timestamps are retained as raw observations with no inferred expiry.
	if s.Expire != nil {
		switch expire := *s.Expire; {
		case expire == 0:
			v.ExpiryState = "not-reported-or-no-expiry"
		case expire > 0 && expire <= time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC).Unix():
			at := time.Unix(expire, 0).UTC()
			v.ExpiresAt = &at
			v.ExpiryState = "active"
			if !at.After(now) {
				v.ExpiryState = "expired"
			}
		}
	}
	return v
}

func (v *subscriptionView) summary() string {
	if v == nil {
		return ""
	}
	var details []string
	if v.UsedBytes != nil {
		details = append(details, fmt.Sprintf("used %d B", *v.UsedBytes))
	}
	if v.Total != nil && *v.Total > 0 {
		details = append(details, fmt.Sprintf("total %d B", *v.Total))
	}
	if v.RemainingBytes != nil {
		details = append(details, fmt.Sprintf("remaining %d B", *v.RemainingBytes))
	}
	details = append(details, "quota "+v.QuotaState, "expiry "+v.ExpiryState)
	if v.ExpiresAt != nil {
		details = append(details, v.ExpiresAt.Format(time.RFC3339))
	}
	return "; " + strings.Join(details, ", ")
}

type providerBase struct {
	Name        string          `json:"name"`
	Type        string          `json:"type"`
	VehicleType string          `json:"vehicleType"`
	Proxies     []proxyResource `json:"proxies"`
	UpdatedAt   *time.Time      `json:"updatedAt"`
	RuleCount   *int            `json:"ruleCount"`
	Behavior    string          `json:"behavior"`
	Format      string          `json:"format"`
	TestURL     *string         `json:"testUrl"`
}

type providerResource struct {
	providerBase
	MetadataIncomplete bool              `json:"-"`
	ExpectedStatus     *string           `json:"expectedStatus"`
	SubscriptionInfo   *subscriptionInfo `json:"subscriptionInfo"`
}

func (provider *providerResource) UnmarshalJSON(data []byte) error {
	type wireProvider providerResource
	var decoded wireProvider
	if err := json.Unmarshal(data, &decoded); err == nil {
		*provider = providerResource(decoded)
		return nil
	}
	var base providerBase
	if err := json.Unmarshal(data, &base); err != nil {
		return err
	}
	*provider = providerResource{providerBase: base, MetadataIncomplete: true}
	return nil
}

type providerView struct {
	Name               string            `json:"name"`
	Type               string            `json:"type,omitempty"`
	VehicleType        string            `json:"vehicleType,omitempty"`
	Source             string            `json:"source"`
	UpdatedAt          *time.Time        `json:"updatedAt,omitempty"`
	RuleCount          *int              `json:"ruleCount,omitempty"`
	MemberCount        *int              `json:"memberCount,omitempty"`
	Behavior           string            `json:"behavior,omitempty"`
	Format             string            `json:"format,omitempty"`
	Nodes              []proxyResource   `json:"nodes,omitempty"`
	TestURL            *string           `json:"testUrl,omitempty"`
	ExpectedStatus     *string           `json:"expectedStatus,omitempty"`
	SubscriptionInfo   *subscriptionView `json:"subscriptionInfo,omitempty"`
	MetadataIncomplete bool              `json:"metadataIncomplete,omitempty"`
}

func (p providerResource) view(kind string, detail bool) providerView {
	v := providerView{Name: p.Name, Type: p.Type, VehicleType: p.VehicleType, UpdatedAt: p.UpdatedAt,
		RuleCount: p.RuleCount, Behavior: p.Behavior, Format: p.Format, Source: "unknown",
		TestURL: publicProxyURL(p.TestURL), ExpectedStatus: p.ExpectedStatus, SubscriptionInfo: p.SubscriptionInfo.view(time.Now()), MetadataIncomplete: p.MetadataIncomplete}
	switch p.VehicleType {
	case "Compatible":
		v.Source = "virtual"
	case "File", "HTTP", "Inline":
		v.Source = "configured"
	}
	if kind == "proxies" && p.Proxies != nil {
		count := len(p.Proxies)
		v.MemberCount = &count
		if detail {
			for _, node := range p.Proxies {
				v.Nodes = append(v.Nodes, node)
			}
		}
	}
	return v
}

func providerInventory(ctx context.Context, c *controllerClient, kind string) (map[string]providerResource, *commandError) {
	var data struct {
		Providers map[string]providerResource `json:"providers"`
	}
	if e := c.request(ctx, http.MethodGet, []string{"providers", kind}, nil, nil, &data); e != nil {
		if e.HTTPStatus == 404 {
			e = unsupported("Controller does not expose this provider inventory")
		}
		return nil, e
	}
	if data.Providers == nil {
		return nil, unknown("invalid_response", "Controller did not return a provider inventory")
	}
	return data.Providers, nil
}

func readProvider(ctx context.Context, c *controllerClient, kind, name string) (providerResource, *commandError) {
	if kind == "rules" {
		providers, e := providerInventory(ctx, c, kind)
		if e != nil {
			return providerResource{}, e
		}
		p, found := providers[name]
		if !found {
			return p, failure("not_found", "The rule provider was not found in the Controller inventory")
		}
		if p.Name != name {
			return p, unknown("invalid_response", "Controller did not return the requested rule provider")
		}
		return p, nil
	}
	var p providerResource
	e := c.request(ctx, http.MethodGet, []string{"providers", kind, name}, nil, nil, &p)
	if e == nil && p.Name != name {
		e = unknown("invalid_response", "Controller did not return the requested proxy provider")
	}
	return p, e
}

func (a *application) providersCommand(ctx context.Context, args []string) result {
	if len(args) < 2 || !oneOf(args[0], "proxies", "rules") {
		return invalid("providers", providersHelp)
	}
	kind, action := args[0], args[1]
	op := "providers " + kind + " " + action
	if action == "update" && (len(args) > 3 || (len(args) == 3 && args[2] == "--all")) {
		return a.providerUpdateBatch(ctx, op, kind, args[2:])
	}
	switch {
	case action == "list" && len(args) == 2:
	case action == "update" && len(args) == 3:
	case kind == "proxies" && action == "show" && (len(args) == 3 || len(args) == 4):
	case kind == "proxies" && action == "healthcheck" && len(args) == 3:
		return a.providerHealthcheck(ctx, op, args[2])
	default:
		return invalid("providers", providersHelp)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()

	switch action {
	case "list":
		items, e := providerInventory(ctx, c, kind)
		if e != nil {
			return failed(op, p.ID, e)
		}
		values := make([]providerView, 0, len(items))
		for name, item := range items {
			if name == "" || item.Name != name {
				return failed(op, p.ID, unknown("invalid_response", "Controller returned an invalid provider inventory entry"))
			}
			values = append(values, item.view(kind, false))
		}
		slices.SortFunc(values, func(a, b providerView) int { return strings.Compare(a.Name, b.Name) })
		lines := []string{fmt.Sprintf("%d %s providers", len(values), kind)}
		for _, item := range values {
			lines = append(lines, fmt.Sprintf("%q (%s, %s)%s", item.Name, item.VehicleType, item.Source, item.SubscriptionInfo.summary()))
		}
		return verified(op, p.ID, map[string]any{"providers": values}, strings.Join(lines, "\n"))
	case "show":
		name := args[2]
		if len(args) == 4 {
			node, e := readProxy(ctx, c, []string{"providers", "proxies", name, args[3]}, args[3])
			if e != nil {
				return failed(op, p.ID, e)
			}
			return verified(op, p.ID, map[string]any{"provider": name, "node": node}, fmt.Sprintf("%q in %q (%s)", node.Name, name, node.Type))
		}
		item, e := readProvider(ctx, c, kind, name)
		if e != nil {
			return failed(op, p.ID, e)
		}
		view := item.view(kind, true)
		lines := []string{fmt.Sprintf("%q (%s, %s)%s", name, item.VehicleType, view.Source, view.SubscriptionInfo.summary())}
		for _, node := range item.Proxies {
			lines = append(lines, fmt.Sprintf("%q (%s)", node.Name, node.Type))
		}
		return verified(op, p.ID, view, strings.Join(lines, "\n"))
	default:
		return updateProvider(ctx, c, op, p.ID, kind, args[2])
	}
}

func providerDifferences(before, after providerResource) []string {
	changes := []string{}
	if after.UpdatedAt != nil && !after.UpdatedAt.IsZero() &&
		(before.UpdatedAt != nil && after.UpdatedAt.After(*before.UpdatedAt)) {
		changes = append(changes, "updatedAt")
	}
	if before.Proxies != nil && after.Proxies != nil && !slices.EqualFunc(before.Proxies, after.Proxies, func(a, b proxyResource) bool {
		return a.Name == b.Name && a.Type == b.Type
	}) {
		changes = append(changes, "members")
	}
	if before.RuleCount != nil && after.RuleCount != nil && *before.RuleCount != *after.RuleCount {
		changes = append(changes, "ruleCount")
	}
	return changes
}

func updateProvider(ctx context.Context, c *controllerClient, op, id, kind, name string) result {
	before, e := readProvider(ctx, c, kind, name)
	if e != nil {
		return failed(op, id, e)
	}
	route := "/providers/" + kind + "/{provider}"
	if e := c.request(ctx, http.MethodPut, []string{"providers", kind, name}, nil, nil, nil); e != nil {
		return failed(op, id, runtimeMutationError(e, "Controller does not expose this provider update"))
	}
	ev := []readEvidence{{"PUT", route, "accepted"}}
	readRoute := route
	if kind == "rules" {
		readRoute = "/providers/rules" // upstream intentionally has no per-rule-provider GET
	}
	after, e := readProvider(ctx, c, kind, name)
	if e != nil {
		r := failed(op, id, unknown("readback_unknown", "Controller accepted the provider update, but provider readback failed"))
		r.Evidence = append(ev, readEvidence{"GET", readRoute, "unknown"})
		return r
	}
	ev = append(ev, readEvidence{"GET", readRoute, "verified"})
	changes := providerDifferences(before, after)
	data := map[string]any{"before": before.view(kind, false), "after": after.view(kind, false), "observedChanges": changes}
	if len(changes) == 0 {
		r := failed(op, id, unknown("refresh_unverified", "Controller accepted the update, but no refresh evidence changed"))
		r.Data, r.Evidence = data, ev
		return r
	}
	r := verified(op, id, data, fmt.Sprintf("%q: provider refreshed (%s)", name, strings.Join(changes, ", ")))
	r.Evidence = ev
	return r
}

type providerReading struct {
	probeReading
	SampledAt *time.Time `json:"sampledAt,omitempty"`
}

func providerSamples(before, after providerResource, started time.Time) (map[string]providerReading, int, int) {
	out := make(map[string]providerReading)
	last := make(map[string]time.Time)
	for _, n := range before.Proxies {
		out[n.Name] = providerReading{probeReading: probeReading{State: "unknown"}}
		if before.TestURL == nil {
			continue
		}
		history := n.targetHistory(*before.TestURL)
		if len(history) > 0 {
			last[n.Name] = history[len(history)-1].Time
		}
	}
	if before.TestURL == nil || after.TestURL == nil || *before.TestURL == "" || *before.TestURL != *after.TestURL {
		return out, 0, 0
	}
	var captured, passed int
	for _, n := range after.Proxies {
		if _, wasPresent := out[n.Name]; !wasPresent {
			continue
		}
		history := n.targetHistory(*after.TestURL)
		if len(history) == 0 {
			continue
		}
		latest := history[len(history)-1]
		if latest.Time.Before(started) || !latest.Time.After(last[n.Name]) || latest.Delay < 0 {
			continue
		}
		sample := readProbeSample(latest.Delay)
		out[n.Name] = providerReading{probeReading: sample, SampledAt: &latest.Time}
		captured++
		if sample.State == "verified" {
			passed++
		}
	}
	return out, captured, passed
}

func (a *application) providerHealthcheck(ctx context.Context, op, name string) result {
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	before, e := readProvider(ctx, c, "proxies", name)
	if e != nil {
		return failed(op, p.ID, e)
	}
	const route = "/providers/proxies/{provider}/healthcheck"
	started := time.Now()
	if e := c.request(ctx, http.MethodGet, []string{"providers", "proxies", name, "healthcheck"}, nil, nil, nil); e != nil {
		return failed(op, p.ID, e)
	}
	ev := []readEvidence{{"GET", route, "accepted"}}
	data := map[string]any{"provider": name, "targetSource": "provider_configuration", "sampleSource": "observed_history"}
	after, e := readProvider(ctx, c, "proxies", name)
	if e != nil {
		r := failed(op, p.ID, unknown("readback_unknown", "Controller accepted the provider health check, but its result could not be read back"))
		r.Data, r.Evidence = data, append(ev, readEvidence{"GET", "/providers/proxies/{provider}", "unknown"})
		return r
	}
	ev = append(ev, readEvidence{"GET", "/providers/proxies/{provider}", "verified"})
	samples, captured, passed := providerSamples(before, after, started)
	data["samples"] = samples
	if captured == 0 || (passed == 0 && captured < len(samples)) {
		message := "Controller accepted the provider health check, but no fresh configured-target samples were observed"
		if captured > 0 {
			message = "No successful fresh configured-target sample was observed and some provider member results are missing"
		}
		r := failed(op, p.ID, unknown("sample_missing", message))
		r.Data, r.Evidence = data, ev
		return r
	}
	if captured == len(samples) && passed == 0 {
		r := failed(op, p.ID, failure("test_failed", "All observed provider health-check samples failed"))
		r.Data, r.Evidence = data, ev
		return r
	}
	r := verified(op, p.ID, data, fmt.Sprintf("%q: observed %d successful, %d failed, and %d missing fresh configured-target samples", name, passed, captured-passed, len(samples)-captured))
	r.Evidence = ev
	return r
}
