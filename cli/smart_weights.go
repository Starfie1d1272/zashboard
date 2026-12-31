package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

const smartWeightsHelp = "zashboard smart weights [GROUP]\nRead cached Smart weights; no cache changes or probes are performed."

type smartWeight struct {
	Name   string  `json:"Name"`
	Rank   string  `json:"Rank"`
	Weight float64 `json:"Weight"`
}

func (a *application) smartWeights(ctx context.Context, args []string) result {
	const op = "smart weights"
	if len(args) > 1 || (len(args) == 1 && args[0] == "") {
		return invalid(op, smartWeightsHelp)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if len(args) == 1 {
		name := args[0]
		group, e := readPolicyGroup(ctx, c, name)
		if e != nil {
			return failed(op, p.ID, e)
		}
		if group.Type != "Smart" {
			return failed(op, p.ID, unsupported("The requested policy group is not a Smart group"))
		}
		var data struct {
			Weights []smartWeight `json:"weights"`
		}
		e = c.request(ctx, http.MethodGet, []string{"group", name, "weights"}, nil, nil, &data)
		if e != nil {
			if e.HTTPStatus == 404 || e.HTTPStatus == 405 {
				e = unsupported("Controller does not expose Smart weights")
			}
			return failed(op, p.ID, e)
		}
		if data.Weights == nil {
			return failed(op, p.ID, unknown("invalid_response", "Controller did not return a Smart weight list"))
		}
		lines := []string{fmt.Sprintf("%q: %d cached weights", name, len(data.Weights))}
		for _, w := range data.Weights {
			lines = append(lines, fmt.Sprintf("%q: %g (%s)", w.Name, w.Weight, w.Rank))
		}
		return verified(op, p.ID, map[string]any{"group": name, "weights": data.Weights}, strings.Join(lines, "\n"))
	}
	var data struct {
		Weights map[string][]smartWeight `json:"weights"`
		Errors  map[string]string        `json:"errors"`
	}
	e = c.request(ctx, http.MethodGet, []string{"group", "weights"}, nil, nil, &data)
	if e != nil {
		if e.HTTPStatus == 404 || e.HTTPStatus == 405 {
			e = unsupported("Controller does not expose Smart weights")
		}
		return failed(op, p.ID, e)
	}
	// On official-only builds, /group/weights can resolve to a policy group named
	// "weights" rather than the extension. Require the Smart response envelope.
	if data.Weights == nil {
		return failed(op, p.ID, unsupported("Controller did not expose the Smart weight envelope"))
	}
	// Smart's all-group endpoint may serialize an empty cached ranking as null
	// (the single-group route emits []). Keep every group and use one list shape.
	for group, weights := range data.Weights {
		if weights == nil {
			data.Weights[group] = []smartWeight{}
		}
	}
	unavailable := make([]string, 0, len(data.Errors))
	for group := range data.Errors {
		unavailable = append(unavailable, group)
	}
	slices.Sort(unavailable)
	public := map[string]any{"weights": data.Weights, "unavailableGroups": unavailable}
	if len(data.Weights) == 0 && len(unavailable) > 0 {
		r := failed(op, p.ID, unknown("weights_unavailable", "Controller could not read the Smart weights of any group"))
		r.Data = public
		return r
	}
	groups := make([]string, 0, len(data.Weights))
	for name := range data.Weights {
		groups = append(groups, name)
	}
	slices.Sort(groups)
	lines := []string{fmt.Sprintf("%d Smart groups with cached weight results, %d unavailable", len(groups), len(unavailable))}
	for _, group := range groups {
		lines = append(lines, fmt.Sprintf("%q: %d weights", group, len(data.Weights[group])))
	}
	return verified(op, p.ID, public, strings.Join(lines, "\n"))
}
