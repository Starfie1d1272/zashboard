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

func (a *application) testCommand(ctx context.Context, args []string) result {
	if len(args) < 2 || !oneOf(args[0], "node", "group", "provider") || args[1] == "" {
		return invalid("test", testHelp)
	}
	scope, name := args[0], args[1]
	op := "test " + scope
	if scope == "provider" && len(args) == 2 {
		return a.providerHealthcheck(ctx, op, name)
	}
	member := ""
	flagArgs := args[2:]
	if scope == "provider" {
		if len(flagArgs) == 0 || strings.HasPrefix(flagArgs[0], "--") || flagArgs[0] == "" {
			return invalid(op, testHelp)
		}
		member, flagArgs = flagArgs[0], flagArgs[1:]
	}
	fs := commandFlags(op)
	targetURL := fs.String("url", "", "")
	probeTimeout := fs.Duration("probe-timeout", 3*time.Second, "")
	expected := fs.String("expected", "*", "")
	if fs.Parse(flagArgs) != nil || fs.NArg() != 0 {
		return invalid(op, testHelp)
	}
	u, err := url.Parse(*targetURL)
	if err != nil || len(*targetURL) > 2048 || u.Hostname() == "" || !oneOf(u.Scheme, "http", "https") ||
		u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return invalid(op, "Use --url with an HTTP or HTTPS URL without credentials, a query string, or a fragment")
	}
	if *probeTimeout < time.Millisecond || *probeTimeout > 30*time.Second || *probeTimeout%time.Millisecond != 0 {
		return invalid(op, "--probe-timeout must be a whole number of milliseconds from 1ms to 30s")
	}
	if a.timeout <= *probeTimeout {
		return invalid(op, "--timeout must be greater than --probe-timeout so the Controller can return the result")
	}
	if !validExpectedStatus(*expected) {
		return invalid(op, "--expected must be * or HTTP status codes or ranges, such as 204 or 200/300-399")
	}
	p, c, e := a.target()
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()

	params := url.Values{"url": {*targetURL}, "timeout": {strconv.FormatInt(probeTimeout.Milliseconds(), 10)}, "expected": {*expected}}
	data := map[string]any{"targetUrl": *targetURL, "probeTimeoutMs": probeTimeout.Milliseconds(), "expected": *expected}
	if scope == "group" {
		return runGroupProbe(ctx, c, op, p.ID, name, params, data)
	}

	node, detailPath, probePath, route := name, []string{"proxies", name}, []string{"proxies", name, "delay"}, "/proxies/{node}/delay"
	if scope == "provider" {
		node, detailPath = member, []string{"providers", "proxies", name, member}
		probePath, route = []string{"providers", "proxies", name, member, "healthcheck"}, "/providers/proxies/{provider}/{node}/healthcheck"
		data["provider"] = name
	}
	data["node"] = node
	resource, e := readProxy(ctx, c, detailPath, node)
	if e != nil {
		return failed(op, p.ID, e)
	}
	if resource.group() {
		return failed(op, p.ID, failure("not_a_node", "The requested resource is a policy group; use test group GROUP"))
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
		if e.HTTPStatus == 503 || e.HTTPStatus == 504 {
			data["sample"] = probeReading{State: "failed"}
			e.Code, e.Message = "test_failed", "Controller could not complete the delay test successfully"
		} else if e.state == "unknown" {
			data["sample"] = probeReading{State: "unknown"}
		}
		r := failed(op, p.ID, e)
		r.Data = data
		r.Evidence = []readEvidence{{"GET", route, e.state}}
		return r
	}
	data["sample"] = readProbeSample(*response.Delay)
	r := verified(op, p.ID, data, fmt.Sprintf("%q: %d ms", node, *response.Delay))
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
	if captured == 0 {
		r := failed(op, id, unknown("sample_missing", "Controller returned no usable group delay samples"))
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
