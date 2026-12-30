package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

type routeGroupState struct {
	Now     string
	Members []string
}
type routeRuleState struct {
	Count     int
	UpdatedAt *time.Time
}

type routeController interface {
	verifyLayout(context.Context, routeManifest) *commandError
	group(context.Context, routeSlot) (routeGroupState, *commandError)
	rules(context.Context, routeSlot) (routeRuleState, *commandError)
	targetAvailable(context.Context, routeSlot, routeTarget, routeGroupState) *commandError
	selectNode(context.Context, routeSlot, string) *commandError
	updateRules(context.Context, routeSlot) *commandError
}

type nativeRouteController struct {
	client       *controllerClient
	ruleSnapshot map[string]providerResource
}

func nativeRouteClient(f *routeFS, m routeManifest, timeout time.Duration) (*nativeRouteController, *commandError) {
	c, e := newController(profile{ID: m.Device, Transport: "http", Endpoint: m.Controller}, timeout)
	if e != nil {
		return nil, e
	}
	b, err := f.read("controller-token", 4096, routePrivate)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, failure("route_credential_invalid", "Native Controller credential is unreadable or not private")
	}
	if err == nil {
		token := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
		if len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return nil, failure("route_credential_invalid", "Native Controller credential is invalid")
		}
		c.token = token
	}
	return &nativeRouteController{client: c}, nil
}
func (c *nativeRouteController) verifyLayout(ctx context.Context, m routeManifest) *commandError {
	c.ruleSnapshot = nil
	rules, e := getRules(ctx, c.client)
	if e != nil {
		return e
	}
	// These are the Native renderer's protected local-prefix rules. The
	// managed slots must immediately follow them, in manifest order.
	if len(rules) < 2+len(m.Slots) {
		return unsupported("Controller does not expose the provisioned route layout")
	}
	same := func(r ruleItem, payload, proxy string) bool {
		return oneOf(strings.ToLower(r.Type), "ruleset", "rule-set") && r.Payload == payload && r.Proxy == proxy && (r.Extra == nil || r.Extra.Disabled == nil || !*r.Extra.Disabled)
	}
	if !same(rules[0], "private", "DIRECT") || !same(rules[1], "private-ip", "DIRECT") {
		return unsupported("Native protected local route prefix does not match the provisioned layout")
	}
	for i, slot := range m.Slots {
		if !same(rules[i+2], slot.RuleProvider, slot.Group) {
			return unsupported("Managed route slots are absent, disabled or out of order")
		}
	}
	for _, r := range rules[2+len(m.Slots):] {
		if strings.HasPrefix(r.Payload, "zashboard-route-") || strings.HasPrefix(r.Proxy, "zashboard-route-") {
			return unsupported("Controller contains an additional managed route rule")
		}
	}
	return nil
}
func (c *nativeRouteController) group(ctx context.Context, slot routeSlot) (routeGroupState, *commandError) {
	p, e := readPolicyGroup(ctx, c.client, slot.Group)
	if e != nil {
		return routeGroupState{}, e
	}
	if p.Type != "Selector" || p.Now == nil || p.All == nil || len(*p.All) == 0 || (*p.All)[0] != "REJECT" || !slices.Contains(*p.All, *p.Now) || !routeName(*p.Now) {
		return routeGroupState{}, unsupported("Managed route group does not expose the expected safe selector")
	}
	if c.client.token != "" && strings.Contains(*p.Now, c.client.token) {
		return routeGroupState{}, unknown("invalid_response", "Controller returned an unsafe managed selector identity")
	}
	if slot.Provider == nil {
		want := append([]string{"REJECT"}, slot.StaticNodes...)
		if !slices.Equal(want, *p.All) {
			return routeGroupState{}, unsupported("Managed static selector membership changed")
		}
	}
	return routeGroupState{Now: *p.Now, Members: *p.All}, nil
}
func (c *nativeRouteController) rules(ctx context.Context, slot routeSlot) (routeRuleState, *commandError) {
	// The official rule-provider API exposes a shared inventory, not individual
	// GET resources. Read it once per observation pass; every actual targeted
	// mutation clears that snapshot before independent readback.
	if c.ruleSnapshot == nil {
		var e *commandError
		c.ruleSnapshot, e = providerInventory(ctx, c.client, "rules")
		if e != nil {
			return routeRuleState{}, e
		}
	}
	p, ok := c.ruleSnapshot[slot.RuleProvider]
	if !ok || p.Name != slot.RuleProvider {
		return routeRuleState{}, failure("not_found", "Managed rule provider is absent from the Controller inventory")
	}
	if p.VehicleType != "File" || !strings.EqualFold(p.Behavior, "classical") || !oneOf(strings.ToLower(p.Format), "yaml", "yamlrule") || p.RuleCount == nil || *p.RuleCount < 0 || *p.RuleCount > routeMaxLeases {
		return routeRuleState{}, unsupported("Managed rule provider does not expose the expected local YAML state")
	}
	return routeRuleState{*p.RuleCount, p.UpdatedAt}, nil
}
func (c *nativeRouteController) targetAvailable(ctx context.Context, slot routeSlot, t routeTarget, g routeGroupState) *commandError {
	if !slot.supports(t) {
		return failure("route_target_invalid", "Target is not provisioned for this slot")
	}
	members := 0
	for _, n := range g.Members {
		if n == t.Node {
			members++
		}
	}
	if members != 1 {
		return failure("route_node_unavailable", "Requested target is not a unique member of the managed Selector")
	}
	if slot.Provider != nil {
		p, e := readProvider(ctx, c.client, "proxies", *slot.Provider)
		if e != nil {
			return e
		}
		if p.VehicleType == "Compatible" || p.Proxies == nil {
			return unsupported("Managed provider is not a concrete proxy provider")
		}
		count := 0
		for _, n := range p.Proxies {
			if n.Name == t.Node && !n.group() {
				count++
			}
		}
		if count != 1 {
			return failure("route_node_unavailable", "Requested node is not a unique member of its provisioned provider")
		}
	}
	return nil
}
func (c *nativeRouteController) selectNode(ctx context.Context, slot routeSlot, node string) *commandError {
	return c.client.request(ctx, http.MethodPut, []string{"proxies", slot.Group}, nil, map[string]string{"name": node}, nil)
}
func (c *nativeRouteController) updateRules(ctx context.Context, slot routeSlot) *commandError {
	c.ruleSnapshot = nil
	return c.client.request(ctx, http.MethodPut, []string{"providers", "rules", slot.RuleProvider}, nil, nil, nil)
}

type routeEngineFiles interface {
	readSlot(routeSlot) ([]byte, error)
	writeSlot(routeSlot, []byte) error
	saveState(routeState) error
}

func (f *routeFS) readSlot(slot routeSlot) ([]byte, error) {
	return f.read(slot.File, routeStateLimit, routePrivate)
}
func (f *routeFS) writeSlot(slot routeSlot, b []byte) error {
	return f.write(slot.File, b, routePrivate)
}

type routeEngine struct {
	files      routeEngineFiles
	controller routeController
}

func routeSameObservation(a, b routeObservation) bool {
	countEqual := a.RuleCount == nil && b.RuleCount == nil || a.RuleCount != nil && b.RuleCount != nil && *a.RuleCount == *b.RuleCount
	timeEqual := func(x, y *time.Time) bool { return x == nil && y == nil || x != nil && y != nil && x.Equal(*y) }
	return a.State == b.State && a.Generation == b.Generation && a.Phase == b.Phase && a.GroupNow == b.GroupNow && countEqual && a.FileSHA256 == b.FileSHA256 && timeEqual(a.ProviderUpdatedAt, b.ProviderUpdatedAt) && timeEqual(a.BeforeUpdate, b.BeforeUpdate) && a.TrafficVerified == b.TrafficVerified
}
func (e routeEngine) record(s *routeState, slot routeSlot, o routeObservation) *commandError {
	// Repeated unchanged observations are already persisted. Do not rewrite
	// every stable slot on every periodic timer wakeup. Pending intents are
	// still durably recorded before any possible mutation.
	if previous, ok := s.Observed[slot.ID]; ok && o.State != "pending" && routeSameObservation(previous, o) {
		return nil
	}
	o.ObservedAt = time.Now().UTC()
	s.Observed[slot.ID] = o
	if e.files.saveState(*s) != nil {
		return unknown("route_state_unavailable", "Cannot persist managed route state; no further mutation was attempted")
	}
	return nil
}
func slotLeases(s routeState, id string) []routeLease {
	var out []routeLease
	for _, l := range s.Leases {
		if l.Slot == id {
			out = append(out, l)
		}
	}
	return out
}
func routeTimestampChanged(a, b *time.Time) bool {
	return a != nil && b != nil && !a.Equal(*b) && !b.IsZero()
}
func routeProviderConfirmed(before, after routeRuleState, want int) bool {
	return after.Count == want && (before.Count != want || routeTimestampChanged(before.UpdatedAt, after.UpdatedAt))
}

// clear or publish one provider; record intent before file and Controller
// mutation. A failed HTTP response can still be verified by independent
// readback. No request is retried within this operation.
func (e routeEngine) reload(ctx context.Context, s *routeState, slot routeSlot, g routeGroupState, before routeRuleState, payload []byte, want int, phase string) (routeRuleState, *commandError) {
	digest := routeDigest(payload)
	o := routeObservation{State: "pending", Generation: s.Generation, Phase: phase, GroupNow: g.Now, RuleCount: &before.Count, FileSHA256: digest, BeforeUpdate: before.UpdatedAt}
	if err := e.record(s, slot, o); err != nil {
		return before, err
	}
	current, err := e.files.readSlot(slot)
	if err != nil {
		return before, failure("route_slot_unreadable", "Managed provider file is unreadable")
	}
	if routeDigest(current) != digest {
		if err = e.files.writeSlot(slot, payload); err != nil {
			return before, unknown("route_slot_write_unknown", "Cannot verify the managed provider file write")
		}
	}
	// When clearing an already-empty runtime provider, no mutation is
	// needed. No existing traffic can match an empty provider.
	if want == 0 && before.Count == 0 {
		return before, nil
	}
	mutation := e.controller.updateRules(ctx, slot)
	after, re := e.controller.rules(ctx, slot)
	if re == nil && routeProviderConfirmed(before, after, want) {
		return after, nil
	}
	if mutation != nil && mutation.state != "unknown" && re == nil && after.Count != want {
		return after, mutation
	}
	return after, unknown("route_provider_unconfirmed", "Managed provider update could not be verified; reconcile by observed state before any retry")
}

func (e routeEngine) applySlot(ctx context.Context, s *routeState, slot routeSlot) *commandError {
	leases := slotLeases(*s, slot.ID)
	want := routePayload(leases)
	digest := routeDigest(want)
	g, err := e.controller.group(ctx, slot)
	if err != nil {
		return err
	}
	p, err := e.controller.rules(ctx, slot)
	if err != nil {
		return err
	}
	b, readErr := e.files.readSlot(slot)
	if readErr != nil {
		return failure("route_slot_unreadable", "Managed provider file is unreadable")
	}
	actualDigest := routeDigest(b)
	old := s.Observed[slot.ID]
	targetOK := false
	var targetErr *commandError
	if len(leases) > 0 {
		targetErr = e.controller.targetAvailable(ctx, slot, leases[0].Target, g)
		targetOK = targetErr == nil && g.Now == leases[0].Target.Node
	}
	// Stable/readback-only path. Matching count by itself cannot prove
	// contents; require the prior confirmed file, or a recoverable pending
	// update whose count/timestamp has independently advanced.
	if len(leases) > 0 && targetOK && p.Count == len(leases) && actualDigest == digest && old.FileSHA256 == digest {
		confirmed := old.State == "verified"
		if old.State == "pending" && old.Phase == "publish" && old.RuleCount != nil {
			confirmed = routeProviderConfirmed(routeRuleState{*old.RuleCount, old.BeforeUpdate}, p, len(leases))
		}
		if confirmed {
			return e.record(s, slot, routeObservation{State: "verified", Generation: s.Generation, GroupNow: g.Now, RuleCount: &p.Count, FileSHA256: digest, ProviderUpdatedAt: p.UpdatedAt})
		}
	}
	// Never select another node while a previous managed provider could
	// still match. Clear and verify zero before touching a selector.
	empty := routePayload(nil)
	if p.Count != 0 || actualDigest != routeDigest(empty) {
		p, err = e.reload(ctx, s, slot, g, p, empty, 0, "clear")
		if err != nil {
			return err
		}
	}
	if p.Count != 0 {
		return unknown("route_clear_unconfirmed", "Managed route provider was not verified empty; selection was not changed")
	}
	if len(leases) == 0 {
		return e.record(s, slot, routeObservation{State: "empty", Generation: s.Generation, RuleCount: &p.Count, FileSHA256: routeDigest(empty), ProviderUpdatedAt: p.UpdatedAt})
	}
	// If the target disappeared during provider refresh, leave the slot
	// empty rather than let a fallback selector route that domain.
	if targetErr != nil {
		if e.record(s, slot, routeObservation{State: "unknown", Generation: s.Generation, Phase: "select", RuleCount: &p.Count, FileSHA256: routeDigest(empty), ProviderUpdatedAt: p.UpdatedAt}) != nil {
			return unknown("route_state_unavailable", "Could not persist unavailable target state")
		}
		return targetErr
	}
	node := leases[0].Target.Node
	if g.Now != node {
		if err = e.record(s, slot, routeObservation{State: "pending", Generation: s.Generation, Phase: "select", RuleCount: &p.Count, FileSHA256: routeDigest(empty), GroupNow: g.Now}); err != nil {
			return err
		}
		mutation := e.controller.selectNode(ctx, slot, node)
		g, err = e.controller.group(ctx, slot)
		if err != nil || g.Now != node {
			if mutation != nil && mutation.state != "unknown" && err == nil {
				return mutation
			}
			return unknown("route_selection_unconfirmed", "Managed selector did not verify the requested node; provider remains empty")
		}
	}
	// Recheck membership after selection; no traffic is probed.
	if err = e.controller.targetAvailable(ctx, slot, leases[0].Target, g); err != nil {
		return err
	}
	p, err = e.reload(ctx, s, slot, g, p, want, len(leases), "publish")
	if err != nil {
		return err
	}
	g, err = e.controller.group(ctx, slot)
	groupReadable := err == nil
	if groupReadable && g.Now == node {
		err = e.controller.targetAvailable(ctx, slot, leases[0].Target, g)
	}
	if err != nil || g.Now != node {
		// Selection drift after publication is anomalous. Make one explicit
		// clearing attempt, using observed provider count; never select again
		// blindly or claim that traffic followed the requested target.
		if groupReadable {
			_, _ = e.reload(ctx, s, slot, g, p, empty, 0, "clear")
		}
		return unknown("route_selection_changed", "Managed selector changed during publication; reconcile before retrying")
	}
	return e.record(s, slot, routeObservation{State: "verified", Generation: s.Generation, GroupNow: g.Now, RuleCount: &p.Count, FileSHA256: digest, ProviderUpdatedAt: p.UpdatedAt})
}

func (e routeEngine) reconcile(ctx context.Context, s *routeState, m routeManifest) *commandError {
	if err := e.controller.verifyLayout(ctx, m); err != nil {
		for _, slot := range m.Slots {
			if markErr := e.markUnknown(s, slot); markErr != nil {
				return markErr
			}
		}
		return err
	}
	var first *commandError
	// A replacement across slots must remove the old matching rule before
	// publishing the new one, even if the new slot is earlier in the layout.
	previous := ""
	if s.Pending != nil && s.Pending.PreviousSlot != "" {
		previous = s.Pending.PreviousSlot
		slot, _ := m.slot(previous)
		if err := e.applySlot(ctx, s, slot); err != nil {
			if markErr := e.markUnknown(s, slot); markErr != nil {
				return markErr
			}
			return err
		}
	}
	for _, slot := range m.Slots {
		if slot.ID == previous {
			continue
		}
		if err := e.applySlot(ctx, s, slot); err != nil {
			if first == nil {
				first = err
			}
			// Keep the pending phase and timestamp if a mutation was
			// attempted, so the next pass can recover without a blind retry.
			if err.Code == "route_state_unavailable" {
				return err
			}
			if markErr := e.markUnknown(s, slot); markErr != nil {
				return markErr
			}
		}
	}
	return first
}
func (e routeEngine) markUnknown(s *routeState, slot routeSlot) *commandError {
	o := s.Observed[slot.ID]
	if o.State == "pending" {
		return nil
	} // preserve intent/timestamp for readback recovery
	o.State = "unknown"
	o.Generation = s.Generation
	return e.record(s, slot, o)
}
func (e routeEngine) offline(s *routeState, m routeManifest) *commandError {
	empty := routePayload(nil)
	for _, slot := range m.Slots {
		b, err := e.files.readSlot(slot)
		if err != nil {
			return failure("route_slot_unreadable", "Managed provider file is unreadable")
		}
		if routeDigest(b) != routeDigest(empty) {
			if err = e.files.writeSlot(slot, empty); err != nil {
				return unknown("route_slot_write_unknown", "Could not verify the pre-start empty provider file")
			}
		}
		// Offline says only that the local file is empty. Runtime state is
		// unobserved until the post-start reconciliation.
		if err := e.record(s, slot, routeObservation{State: "pending", Generation: s.Generation, Phase: "clear", FileSHA256: routeDigest(empty)}); err != nil {
			return err
		}
	}
	return nil
}
