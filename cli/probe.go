package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const testHelp = `zashboard test node NODE --url URL [--probe-timeout 3s] [--expected 204]
zashboard test group GROUP --url URL [--probe-timeout 3s] [--expected 204]
zashboard test provider PROVIDER NODE --url URL [--probe-timeout 3s] [--expected 204]
zashboard test provider PROVIDER
zashboard test nodes (NODE [NODE...] | --all) --url URL [--probe-timeout 3s] [--expected 204]
zashboard test groups (GROUP [GROUP...] | --all) --url URL [--probe-timeout 3s] [--expected 204]
zashboard test group-members (GROUP [GROUP...] | --all) --url URL [--probe-timeout 3s] [--expected 204]
zashboard test provider-members PROVIDER (NODE [NODE...] | --all) --url URL [--probe-timeout 3s] [--expected 204]

Batch scopes are explicit. Manual members test eligible leaf nodes, never silently
fall back from a group/provider probe or switch a group selection. At most three
outer Controller requests run concurrently; group endpoints can test their own
members internally. Batch group --all skips GLOBAL and empty groups. No retries.
A whole-provider test uses its configured health check and may probe every member.
Group tests are supported on verified Controller builds and preserve fixed members.
Use --timeout to set the CLI's separate Controller request deadline.`

type probeReading struct {
	State   string `json:"state"`
	DelayMS int    `json:"delayMs,omitempty"`
}

func readProbeSample(delay int) probeReading {
	switch {
	case delay < 0:
		return probeReading{State: "unknown"}
	case delay == 0:
		return probeReading{State: "failed"}
	default:
		return probeReading{State: "verified", DelayMS: delay}
	}
}

func validExpectedStatus(s string) bool {
	if s == "*" {
		return true
	}
	terms := strings.Split(strings.ReplaceAll(s, ",", "/"), "/")
	if len(terms) > 28 {
		return false
	}
	for _, term := range terms {
		lo, hi, rangeTerm := strings.Cut(term, "-")
		low, e := strconv.Atoi(lo)
		if e != nil || len(lo) != 3 || low < 100 || low > 599 {
			return false
		}
		if rangeTerm {
			high, e := strconv.Atoi(hi)
			if e != nil || len(hi) != 3 || high < low || high > 599 {
				return false
			}
		}
	}
	return true
}

type probeOptions struct {
	url      string
	timeout  time.Duration
	expected string
}

func (o probeOptions) params() url.Values {
	return url.Values{"url": {o.url}, "timeout": {strconv.FormatInt(o.timeout.Milliseconds(), 10)}, "expected": {o.expected}}
}

func (o probeOptions) data() map[string]any {
	return map[string]any{"targetUrl": o.url, "probeTimeoutMs": o.timeout.Milliseconds(), "expected": o.expected}
}

func (a *application) parseProbeOptions(op string, flagArgs []string) (probeOptions, *commandError) {
	fs := commandFlags(op)
	targetURL := fs.String("url", "", "")
	probeTimeout := fs.Duration("probe-timeout", 3*time.Second, "")
	expected := fs.String("expected", "*", "")
	if fs.Parse(flagArgs) != nil || fs.NArg() != 0 {
		return probeOptions{}, usage(testHelp)
	}
	u, err := url.Parse(*targetURL)
	if err != nil || len(*targetURL) > 2048 || u.Hostname() == "" || !oneOf(u.Scheme, "http", "https") ||
		u.User != nil || strings.Contains(*targetURL, "#") || u.RawQuery != "" || u.ForceQuery {
		return probeOptions{}, usage("Use --url with an HTTP or HTTPS URL without credentials, a query string, or a fragment")
	}
	if *probeTimeout < time.Millisecond || *probeTimeout > 30*time.Second || *probeTimeout%time.Millisecond != 0 {
		return probeOptions{}, usage("--probe-timeout must be a whole number of milliseconds from 1ms to 30s")
	}
	if a.timeout <= *probeTimeout {
		return probeOptions{}, usage("--timeout must be greater than --probe-timeout so the Controller can return the result")
	}
	if !validExpectedStatus(*expected) {
		return probeOptions{}, usage("--expected must be * or HTTP status codes or ranges, such as 204 or 200/300-399")
	}
	return probeOptions{url: *targetURL, timeout: *probeTimeout, expected: *expected}, nil
}

func (a *application) testCommand(ctx context.Context, args []string) result {
	if len(args) > 0 && oneOf(args[0], "nodes", "groups", "group-members", "provider-members") {
		return a.probeBatch(ctx, args[0], args[1:])
	}
	if len(args) < 2 || !oneOf(args[0], "node", "group", "provider") || args[1] == "" {
		return invalid("test", testHelp)
	}
	scope, name := args[0], args[1]
	op := "test " + scope
	if scope == "provider" && len(args) == 2 {
		return a.providerHealthcheck(ctx, op, name)
	}
	provider, node := "", name
	flagArgs := args[2:]
	if scope == "provider" {
		if len(flagArgs) == 0 || strings.HasPrefix(flagArgs[0], "--") || flagArgs[0] == "" {
			return invalid(op, testHelp)
		}
		provider, node, flagArgs = name, flagArgs[0], flagArgs[1:]
	}
	o, e := a.parseProbeOptions(op, flagArgs)
	if e != nil {
		return failed(op, "", e)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if scope == "group" {
		return runGroupProbe(ctx, c, op, p.ID, name, o.params(), o.data())
	}
	return runNodeProbe(ctx, c, op, p.ID, provider, node, o, false)
}

func runNodeProbe(ctx context.Context, c *controllerClient, op, id, provider, node string, o probeOptions, leafOnly bool) result {
	params, data := o.params(), o.data()
	detailPath, probePath, route := []string{"proxies", node}, []string{"proxies", node, "delay"}, "/proxies/{node}/delay"
	if provider != "" {
		detailPath = []string{"providers", "proxies", provider, node}
		probePath, route = []string{"providers", "proxies", provider, node, "healthcheck"}, "/providers/proxies/{provider}/{node}/healthcheck"
		data["provider"] = provider
	}
	data["node"] = node
	resource, e := readProxy(ctx, c, detailPath, node)
	if e != nil {
		return failed(op, id, e)
	}
	if resource.group() {
		return failed(op, id, failure("not_a_node", "The requested resource is a policy group; use test group GROUP"))
	}
	if leafOnly && !latencyTestable(resource) {
		return failed(op, id, unsupported("This node type is not eligible for latency testing"))
	}
	var response struct {
		Delay *int `json:"delay"`
	}
	e = c.request(ctx, http.MethodGet, probePath, params, nil, &response)
	if e == nil && (response.Delay == nil || *response.Delay < 0) {
		e = unknown("sample_missing", "Controller returned no usable delay sample")
	}
	if e == nil && *response.Delay == 0 {
		e = failure("test_failed", "Controller reported a failed delay test (0 ms)")
	}
	if e != nil {
		if e.probeReply == "node_failure" || e.Code == "test_failed" {
			data["sample"] = probeReading{State: "failed"}
			if e.probeReply == "node_failure" {
				status := e.HTTPStatus
				e = failure("test_failed", "Controller reported a node delay test failure")
				e.HTTPStatus = status
			}
		} else {
			data["sample"] = probeReading{State: "unknown"}
			if e.HTTPStatus >= 500 {
				status := e.HTTPStatus
				e = unknown("probe_unconfirmed", "Controller or gateway returned an error without a verified node measurement")
				e.HTTPStatus = status
			}
		}
		r := failed(op, id, e)
		r.Data = data
		r.Evidence = []readEvidence{{"GET", route, e.state}}
		return r
	}
	data["sample"] = readProbeSample(*response.Delay)
	r := verified(op, id, data, fmt.Sprintf("%q: %d ms", node, *response.Delay))
	r.Evidence = []readEvidence{{"GET", route, "verified"}}
	return r
}

func runGroupProbe(ctx context.Context, c *controllerClient, op, id, name string, params url.Values, data map[string]any) result {
	group, e := readPolicyGroup(ctx, c, name)
	if e != nil {
		return failed(op, id, e)
	}
	var version controllerVersion
	if e := c.request(ctx, http.MethodGet, []string{"version"}, nil, nil, &version); e != nil {
		return failed(op, id, e)
	}
	// These pinned baselines are known to honor keep-fixed=true; the Controller has
	// no safe runtime negotiation for the flag. An unverified fork must not probe.
	if !version.Meta || !oneOf(version.Version, "v1.19.36", "1.19.36", "alpha-e0859c4", "alpha-e0859c46", "alpha-399800c", "alpha-smart-15d3fbb", "alpha-smart-15d3fbb6") {
		return failed(op, id, unsupported("This Controller build is not verified to preserve fixed members during group tests; use test node on a named member"))
	}
	params.Set("keep-fixed", "true")
	data["group"], data["keepFixed"] = name, true
	const route = "/group/{group}/delay"
	var delays map[string]int
	e = c.request(ctx, http.MethodGet, []string{"group", name, "delay"}, params, nil, &delays)
	if e != nil {
		if e.HTTPStatus >= 500 {
			status, reply := e.HTTPStatus, e.probeReply
			e = unknown("probe_unconfirmed", "Controller or gateway returned an error without verified group measurements")
			if reply == "group_no_samples" {
				e = unknown("sample_missing", "Controller reported that no group member supplied a delay sample")
			}
			e.HTTPStatus = status
		}
		r := failed(op, id, e)
		r.Data, r.Evidence = data, []readEvidence{{"GET", route, e.state}}
		return r
	}
	samples := make(map[string]probeReading)
	if group.All != nil {
		for _, member := range *group.All {
			samples[member] = probeReading{State: "unknown"}
		}
	}
	var captured, passed int
	for member, delay := range delays {
		sample := readProbeSample(delay)
		samples[member] = sample
		if sample.State != "unknown" {
			captured++
		}
		if sample.State == "verified" {
			passed++
		}
	}
	data["samples"] = samples
	evidence := []readEvidence{{"GET", "/version", "verified"}, {"GET", route, "verified"}}
	if captured == 0 || (passed == 0 && captured < len(samples)) {
		message := "Controller returned no usable group delay samples"
		if captured > 0 {
			message = "No successful group delay sample was observed and some member results are missing"
		}
		r := failed(op, id, unknown("sample_missing", message))
		r.Data, r.Evidence = data, evidence
		return r
	}
	if captured == len(samples) && passed == 0 {
		r := failed(op, id, failure("test_failed", "All reported group delay tests failed"))
		r.Data, r.Evidence = data, evidence
		return r
	}
	r := verified(op, id, data, fmt.Sprintf("%q: %d succeeded, %d failed, %d without a sample", name, passed, captured-passed, len(samples)-captured))
	r.Evidence = evidence
	return r
}
