package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const groupsHelp = `zashboard groups list
zashboard groups show GROUP
zashboard groups select GROUP MEMBER
zashboard groups unpin GROUP

Select/unpin verify the Controller's group state, not the route of real traffic.`
const nodesHelp = `zashboard nodes list
zashboard nodes show NODE

Nodes list shows non-group entries in the Controller /proxies inventory, not a complete provider-member inventory.
For provider members, use providers proxies list and providers proxies show PROVIDER [NODE].`

type proxySample struct {
	Time  time.Time `json:"time"`
	Delay int       `json:"delay"`
}

type proxyHealth struct {
	History []proxySample `json:"history"`
}

type proxyResource struct {
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	All      *[]string     `json:"all,omitempty"`
	Now      *string       `json:"now,omitempty"`
	Fixed    *string       `json:"fixed,omitempty"`
	Alive    *bool         `json:"alive,omitempty"`
	History  []proxySample `json:"history,omitempty"`
	Provider string        `json:"provider-name,omitempty"`
}

func (node proxyResource) group() bool {
	return node.All != nil || oneOf(node.Type, "Selector", "URLTest", "Fallback", "LoadBalance", "Smart", "Relay")
}

func readProxy(ctx context.Context, c *controllerClient, path []string, name string) (proxyResource, *commandError) {
	var node proxyResource
	e := c.request(ctx, http.MethodGet, path, nil, nil, &node)
	if e == nil && (node.Name != name || node.Type == "") {
		e = unknown("invalid_response", "Controller did not return the requested proxy resource")
	}
	return node, e
}

func readPolicyGroup(ctx context.Context, c *controllerClient, name string) (proxyResource, *commandError) {
	g, e := readProxy(ctx, c, []string{"group", name}, name)
	if e == nil && !g.group() {
		e = unknown("invalid_response", "Controller did not return the requested policy group")
	}
	return g, e
}

func proxyListResult(op, profile, kind string, values []proxyResource) result {
	slices.SortFunc(values, func(a, b proxyResource) int { return strings.Compare(a.Name, b.Name) })
	items := make([]string, 0, len(values))
	for _, node := range values {
		items = append(items, fmt.Sprintf("%q (%s)", node.Name, node.Type))
	}
	human := fmt.Sprintf("%d %s", len(items), kind)
	data := map[string]any{kind: values}
	if kind == "nodes" {
		data["inventoryScope"] = "controller-proxies"
		data["providerMembersEnumerated"] = false
		data["providerMembersCommand"] = "providers proxies show PROVIDER [NODE]"
		human += " in /proxies (provider members not enumerated)"
	}
	if len(items) > 0 {
		human += "\n" + strings.Join(items, "\n")
	}
	return verified(op, profile, data, human)
}

func (a *application) groupsCommand(ctx context.Context, args []string) result {
	if len(args) == 0 {
		return invalid("groups", groupsHelp)
	}
	op := "groups " + args[0]
	if (args[0] == "list" && len(args) != 1) || (oneOf(args[0], "show", "unpin") && len(args) != 2) ||
		(args[0] == "select" && len(args) != 3) || !oneOf(args[0], "list", "show", "select", "unpin") {
		return invalid("groups", groupsHelp)
	}
	p, c, e := a.target()
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if args[0] == "list" {
		var data struct {
			Proxies json.RawMessage `json:"proxies"`
		}
		if e := c.request(ctx, http.MethodGet, []string{"group"}, nil, nil, &data); e != nil {
			if e.HTTPStatus == 404 {
				e = unsupported("Controller does not expose the policy group list")
			}
			return failed(op, p.ID, e)
		}
		var groups []proxyResource
		if len(data.Proxies) == 0 || json.Unmarshal(data.Proxies, &groups) != nil {
			return failed(op, p.ID, unknown("invalid_response", "Controller did not return a policy group inventory"))
		}
		values := make([]proxyResource, 0, len(groups))
		for _, node := range groups {
			if node.Name == "" || node.Type == "" || !node.group() {
				return failed(op, p.ID, unknown("invalid_response", "Controller returned an invalid policy group"))
			}
			values = append(values, node)
		}
		return proxyListResult(op, p.ID, "groups", values)
	}

	before, e := readPolicyGroup(ctx, c, args[1])
	if e != nil {
		return failed(op, p.ID, e)
	}
	if args[0] == "show" {
		current := "not reported"
		if before.Now != nil {
			current = fmt.Sprintf("%q", *before.Now)
		}
		return verified(op, p.ID, before, fmt.Sprintf("%q (%s): current %s", before.Name, before.Type, current))
	}
	return mutateGroup(ctx, c, op, p.ID, args, before)
}

func mutateGroup(ctx context.Context, c *controllerClient, op, id string, args []string, before proxyResource) result {
	selector := before.Type == "Selector"
	if !selector && !oneOf(before.Type, "URLTest", "Fallback", "Smart") {
		return failed(op, id, unsupported("This policy group does not support explicit member selection"))
	}
	if !selector && before.Fixed == nil {
		return failed(op, id, unsupported("Controller does not expose the fixed member needed to verify this operation"))
	}
	method := http.MethodDelete
	var body any
	if args[0] == "select" {
		if before.All == nil {
			return failed(op, id, unknown("members_unknown", "Controller did not report this group's members; selection was not sent"))
		}
		if args[2] == "" || !slices.Contains(*before.All, args[2]) {
			return failed(op, id, failure("member_not_found", "The requested member is not in this policy group; run groups show GROUP"))
		}
		method, body = http.MethodPut, map[string]string{"name": args[2]}
	} else if selector {
		return failed(op, id, unsupported("A manual Selector has no automatic selection to restore"))
	}
	if e := c.request(ctx, method, []string{"proxies", before.Name}, nil, body, nil); e != nil {
		return failed(op, id, runtimeMutationError(e, "Controller does not expose this policy group mutation"))
	}
	ev := []readEvidence{{method, "/proxies/{group}", "accepted"}}
	after, e := readPolicyGroup(ctx, c, before.Name)
	if e != nil || before.Type != after.Type {
		r := failed(op, id, unknown("readback_unknown", "Controller accepted the group change, but the group state could not be verified"))
		r.Evidence = append(ev, readEvidence{"GET", "/group/{group}", "unknown"})
		return r
	}
	want := ""
	if method == http.MethodPut {
		want = args[2]
	}
	actual, field := after.Fixed, "fixed"
	if selector {
		actual, field = after.Now, "now"
	}
	ev = append(ev, readEvidence{"GET", "/group/{group}", "verified"})
	data := map[string]any{"group": after, "observedField": field, "requested": want, "trafficRouteVerified": false}
	if actual == nil || *actual != want {
		r := failed(op, id, unknown("readback_mismatch", "Controller accepted the group change, but readback did not confirm the requested state"))
		r.Evidence, r.Data = ev, data
		return r
	}
	human := fmt.Sprintf("%q: Controller %s is %q; traffic route not tested", after.Name, field, want)
	if method == http.MethodDelete {
		human = fmt.Sprintf("%q: fixed member cleared; traffic route not tested", after.Name)
	}
	r := verified(op, id, data, human)
	r.Evidence = ev
	return r
}

func (a *application) nodesCommand(ctx context.Context, args []string) result {
	if len(args) == 0 || !oneOf(args[0], "list", "show") || (args[0] == "list" && len(args) != 1) ||
		(args[0] == "show" && len(args) != 2) {
		return invalid("nodes", nodesHelp)
	}
	op := "nodes " + args[0]
	p, c, e := a.target()
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if args[0] == "show" {
		node, e := readProxy(ctx, c, []string{"proxies", args[1]}, args[1])
		if e != nil {
			return failed(op, p.ID, e)
		}
		if node.group() {
			return failed(op, p.ID, failure("not_a_node", "The requested resource is a policy group; use groups show GROUP"))
		}
		return verified(op, p.ID, node, fmt.Sprintf("%q (%s)", node.Name, node.Type))
	}
	var data struct {
		Proxies map[string]proxyResource `json:"proxies"`
	}
	e = c.request(ctx, http.MethodGet, []string{"proxies"}, nil, nil, &data)
	if e != nil {
		return failed(op, p.ID, e)
	}
	if data.Proxies == nil {
		return failed(op, p.ID, unknown("invalid_response", "Controller did not return a proxy inventory"))
	}
	values := make([]proxyResource, 0, len(data.Proxies))
	for name, node := range data.Proxies {
		if name != node.Name || node.Type == "" {
			return failed(op, p.ID, unknown("invalid_response", "Controller returned an invalid proxy inventory entry"))
		}
		if !node.group() {
			values = append(values, node)
		}
	}
	return proxyListResult(op, p.ID, "nodes", values)
}
