package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

const groupsHelp = `zashboard groups list
zashboard groups show GROUP
zashboard groups select GROUP MEMBER [--close-old-connections] [--no-record-receipt]
zashboard groups unpin GROUP [--no-record-receipt]

Select/unpin verify the Controller's group state, not the route of real traffic.
Only explicit --close-old-connections snapshots existing group-chain connections before select and closes those IDs after a verified effective member change. No new or unrelated connection is closed. A cleanup failure is reported separately from the successful selection.
Actual select/unpin attempts automatically record a best-effort operation receipt only to a matching configured local Recorder; --no-record-receipt opts out. Receipt status does not change the selection result.`
const nodesHelp = `zashboard nodes list
zashboard nodes show NODE

Nodes list shows non-group entries in the Controller /proxies inventory, not a complete provider-member inventory.
For provider members, use providers proxies list and providers proxies show PROVIDER [NODE].`

type proxySample struct {
	Time  time.Time `json:"time"`
	Delay int       `json:"delay"`
}

type proxyHealth struct {
	Alive   *bool         `json:"alive,omitempty"`
	History []proxySample `json:"history"`
}

type proxyBase struct {
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	All      *[]string     `json:"all,omitempty"`
	Now      *string       `json:"now,omitempty"`
	Fixed    *string       `json:"fixed,omitempty"`
	Alive    *bool         `json:"alive,omitempty"`
	History  []proxySample `json:"history,omitempty"`
	Provider string        `json:"provider-name,omitempty"`
}

type proxyResource struct {
	proxyBase
	MetadataIncomplete bool                    `json:"metadataIncomplete,omitempty"`
	Extra              *map[string]proxyHealth `json:"extra,omitempty"`
	UDP                *bool                   `json:"udp,omitempty"`
	UOT                *bool                   `json:"uot,omitempty"`
	XUDP               *bool                   `json:"xudp,omitempty"`
	TFO                *bool                   `json:"tfo,omitempty"`
	MPTCP              *bool                   `json:"mptcp,omitempty"`
	SMUX               *bool                   `json:"smux,omitempty"`
	Interface          *string                 `json:"interface,omitempty"`
	RoutingMark        *int64                  `json:"routing-mark,omitempty"`
	DialerProxy        *string                 `json:"dialer-proxy,omitempty"`
	TestURL            *string                 `json:"testUrl,omitempty"`
	ExpectedStatus     *string                 `json:"expectedStatus,omitempty"`
	Icon               *string                 `json:"icon,omitempty"`
	Hidden             *bool                   `json:"hidden,omitempty"`
	Selectable         *bool                   `json:"selectable,omitempty"`
	EmptyFallback      *string                 `json:"emptyFallback,omitempty"`
	PolicyPriority     *string                 `json:"policy-priority,omitempty"`
	UseLightGBM        *bool                   `json:"useLightGBM,omitempty"`
	CollectData        *bool                   `json:"collectData,omitempty"`
	SampleRate         *float64                `json:"sampleRate,omitempty"`
	PreferASN          *bool                   `json:"preferASN,omitempty"`
	Tolerance          *int64                  `json:"tolerance,omitempty"`
}

// The original core projection stays strict; an unknown fork's malformed new
// metadata must not turn a formerly readable group or node into a failed list.
// Official typed responses use the single-pass fast path.
func (node *proxyResource) UnmarshalJSON(data []byte) error {
	type wireProxy proxyResource
	var decoded wireProxy
	if err := json.Unmarshal(data, &decoded); err == nil {
		*node = proxyResource(decoded)
		node.MetadataIncomplete = false
		return nil
	}
	var base proxyBase
	if err := json.Unmarshal(data, &base); err != nil {
		return err
	}
	*node = proxyResource{proxyBase: base, MetadataIncomplete: true}
	return nil
}

// Only expose ordinary HTTP(S) references. URL userinfo, query strings, and
// fragments can contain credentials. Do not expose non-HTTP schemes or data URLs.
func ordinaryHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && len(s) <= 2048 && strings.IndexFunc(s, unicode.IsControl) == -1 &&
		oneOf(u.Scheme, "http", "https") && u.Hostname() != "" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && !strings.Contains(s, "#")
}

func publicProxyURL(s *string) *string {
	if s == nil || *s == "" || ordinaryHTTPURL(*s) {
		return s
	}
	redacted := "[redacted]"
	return &redacted
}

// Keep raw target keys for checking actual configured health samples internally.
// Public serialization preserves all targets, including multiple redacted URLs,
// without merging histories that happen to share a sanitized URL.
func (node proxyResource) MarshalJSON() ([]byte, error) {
	type wireProxy proxyResource
	if node.Extra != nil {
		keys := make([]string, 0, len(*node.Extra))
		for key := range *node.Extra {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		public := make(map[string]proxyHealth, len(keys))
		redacted := 0
		for _, key := range keys {
			name := key
			if !ordinaryHTTPURL(key) {
				redacted++
				name = fmt.Sprintf("[redacted-target-%d]", redacted)
			}
			public[name] = (*node.Extra)[key]
		}
		node.Extra = &public
	}
	node.TestURL = publicProxyURL(node.TestURL)
	node.Icon = publicProxyURL(node.Icon)
	return json.Marshal(wireProxy(node))
}

func (node proxyResource) targetHistory(target string) []proxySample {
	if node.Extra == nil {
		return nil
	}
	return (*node.Extra)[target].History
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

func readProxyInventory(ctx context.Context, c *controllerClient) (map[string]proxyResource, *commandError) {
	var data struct {
		Proxies map[string]proxyResource `json:"proxies"`
	}
	if e := c.request(ctx, http.MethodGet, []string{"proxies"}, nil, nil, &data); e != nil {
		return nil, e
	}
	if data.Proxies == nil {
		return nil, unknown("invalid_response", "Controller did not return a proxy inventory")
	}
	for name, node := range data.Proxies {
		if name == "" || node.Name != name || node.Type == "" {
			return nil, unknown("invalid_response", "Controller returned an invalid proxy inventory entry")
		}
	}
	return data.Proxies, nil
}

func readGroupInventory(ctx context.Context, c *controllerClient) (map[string]proxyResource, *commandError) {
	var data struct {
		Proxies json.RawMessage `json:"proxies"`
	}
	if e := c.request(ctx, http.MethodGet, []string{"group"}, nil, nil, &data); e != nil {
		return nil, e
	}
	var groups []proxyResource
	// Official empty list is null; an absent field or wrong shape is unknown.
	if len(data.Proxies) == 0 || json.Unmarshal(data.Proxies, &groups) != nil {
		return nil, unknown("invalid_response", "Controller did not return a policy group inventory")
	}
	out := make(map[string]proxyResource, len(groups))
	for _, group := range groups {
		if group.Name == "" || group.Type == "" || !group.group() || out[group.Name].Name != "" {
			return nil, unknown("invalid_response", "Controller returned invalid or duplicate group inventory entries")
		}
		out[group.Name] = group
	}
	return out, nil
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
	closeOld, noReceipt := false, false
	count := 0
	if args[0] == "select" {
		count = 3
	} else if args[0] == "unpin" {
		count = 2
	}
	if count != 0 && len(args) >= count {
		for _, flag := range args[count:] {
			switch {
			case flag == "--close-old-connections" && args[0] == "select" && !closeOld:
				closeOld = true
			case flag == "--no-record-receipt" && !noReceipt:
				noReceipt = true
			default:
				return invalid(op, groupsHelp)
			}
		}
		args = args[:count]
	}
	if (args[0] == "list" && len(args) != 1) || (oneOf(args[0], "show", "unpin") && len(args) != 2) ||
		(args[0] == "select" && len(args) != 3) || !oneOf(args[0], "list", "show", "select", "unpin") {
		return invalid("groups", groupsHelp)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if args[0] == "list" {
		groups, e := readGroupInventory(ctx, c)
		if e != nil {
			if e.HTTPStatus == 404 {
				e = unsupported("Controller does not expose the policy group list")
			}
			return failed(op, p.ID, e)
		}
		values := make([]proxyResource, 0, len(groups))
		for _, group := range groups {
			values = append(values, group)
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
	var attempt *groupOperationAttempt
	if !noReceipt {
		attempt = &groupOperationAttempt{}
	}
	var r result
	if closeOld {
		r = selectGroupWithOldConnections(ctx, c, op, p.ID, args, before, attempt)
	} else {
		r = mutateGroup(ctx, c, op, p.ID, args, before, attempt)
	}
	return a.finishGroupReceipt(ctx, p, c, attempt, noReceipt, r)
}

func validateGroupMutation(args []string, before proxyResource) *commandError {
	selector := before.Type == "Selector"
	if !selector && !oneOf(before.Type, "URLTest", "Fallback", "Smart") {
		return unsupported("This policy group does not support explicit member selection")
	}
	if !selector && before.Fixed == nil {
		return unsupported("Controller does not expose the fixed member needed to verify this operation")
	}
	if args[0] == "select" {
		if before.All == nil {
			return unknown("members_unknown", "Controller did not report this group's members; selection was not sent")
		}
		if args[2] == "" || !slices.Contains(*before.All, args[2]) {
			return failure("member_not_found", "The requested member is not in this policy group; run groups show GROUP")
		}
	} else if selector {
		return unsupported("A manual Selector has no automatic selection to restore")
	}
	return nil
}

func mutateGroup(ctx context.Context, c *controllerClient, op, id string, args []string, before proxyResource, attempt *groupOperationAttempt) result {
	if e := validateGroupMutation(args, before); e != nil {
		return failed(op, id, e)
	}
	selector := before.Type == "Selector"
	method := http.MethodDelete
	var body any
	if args[0] == "select" {
		method, body = http.MethodPut, map[string]string{"name": args[2]}
	}
	attempt.begin(ctx, args, before)
	if e := c.request(ctx, method, []string{"proxies", before.Name}, nil, body, nil); e != nil {
		attempt.rejected(e)
		return failed(op, id, runtimeMutationError(e, "Controller does not expose this policy group mutation"))
	}
	attempt.accepted()
	ev := []readEvidence{{method, "/proxies/{group}", "accepted"}}
	after, e := readPolicyGroup(ctx, c, before.Name)
	if e != nil || before.Type != after.Type {
		r := failed(op, id, unknown("readback_unknown", "Controller accepted the group change, but the group state could not be verified"))
		r.Evidence = append(ev, readEvidence{"GET", "/group/{group}", "unknown"})
		return r
	}
	attempt.observe(after)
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
	p, c, e := a.target(ctx)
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
	proxies, e := readProxyInventory(ctx, c)
	if e != nil {
		return failed(op, p.ID, e)
	}
	values := make([]proxyResource, 0, len(proxies))
	for _, node := range proxies {
		if !node.group() {
			values = append(values, node)
		}
	}
	return proxyListResult(op, p.ID, "nodes", values)
}
