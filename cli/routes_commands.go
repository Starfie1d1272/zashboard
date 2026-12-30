package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const routesHelp = `zashboard routes list [--native-root PATH]
zashboard routes add DOMAIN --match exact|suffix --node NODE [--provider NAME] (--ttl DURATION | --permanent) [--replace] [--expected-generation N]
zashboard routes remove DOMAIN --match exact|suffix [--expected-generation N]
zashboard routes receipt REQUEST_ID
zashboard routes provision --native-root PATH --manifest FILE --owner UID_OR_SID [--controller-token-file FILE]
zashboard routes reconcile --native-root PATH (--offline | --online)

Machine-local, opt-in Mihomo Native managed route slots; no remote Controller profile or config reload.
An absent --provider targets a provisioned static node; the named provider must match a provisioned slot.
Local requests are queued to Native's privileged reconciliation task. Receipt verifies observed selector/provider state, never actual traffic.
Offline reconcile empties local provider files before core startup; online reconcile verifies and restores unexpired leases.
`

func routeCommandFailure(op string, err error) result {
	return failed(op, "", failure("route_state_unavailable", "Managed Native route state is unavailable or unsafe; complete Native route provisioning and verify protected permissions"))
}
func routeOpenForUser(path string) (*routeFS, routeManifest, *commandError) {
	var m routeManifest
	fs, e := openRouteFS(path, "")
	if e != nil {
		return nil, m, failure("route_state_unavailable", "Native managed route directory is unavailable or is not securely provisioned")
	}
	m, e = fs.readManifest()
	if e != nil {
		fs.close()
		return nil, m, failure("route_state_unavailable", "Native route manifest is absent, invalid or has unsafe ownership")
	}
	owner, e := routeCurrentOwner()
	if e != nil || (!routePrivileged() && owner != m.Owner) {
		fs.close()
		return nil, m, failure("route_owner_mismatch", "This account is not the provisioned route request owner")
	}
	return fs, m, nil
}

func (a *application) routesCommand(ctx context.Context, args []string) result {
	if len(args) == 0 || !oneOf(args[0], "list", "add", "remove", "receipt", "provision", "reconcile") {
		return invalid("routes", routesHelp)
	}
	op := "routes " + args[0]
	if a.profileID != "" {
		return invalid(op, "Managed routes are local to the device; do not specify --profile")
	}
	switch args[0] {
	case "provision":
		return a.routeProvision(op, args[1:])
	case "reconcile":
		return a.routeReconcile(ctx, op, args[1:])
	}
	fs := commandFlags(op)
	root := fs.String("native-root", "", "Native route-overrides directory")
	var request routeRequest
	var receiptID string
	switch args[0] {
	case "add", "remove":
		if len(args) < 2 {
			return invalid(op, routesHelp)
		}
		d, e := routeDomain(args[1])
		if e != nil {
			return invalid(op, "Provide an explicit DNS domain, not a URL, IP address or protected local domain")
		}
		request = routeRequest{SchemaVersion: routeSchema, Operation: args[0], Domain: d}
		match := fs.String("match", "", "exact or suffix")
		expected := fs.Uint64("expected-generation", 0, "optional observed generation")
		var node, provider, ttl *string
		var permanent, replace *bool
		if args[0] == "add" {
			node = fs.String("node", "", "target node")
			provider = fs.String("provider", "", "exact provider name; omit for static")
			ttl = fs.String("ttl", "", "temporary lease duration")
			permanent = fs.Bool("permanent", false, "permanent lease")
			replace = fs.Bool("replace", false, "explicitly replace same key")
		}
		if fs.Parse(args[2:]) != nil || fs.NArg() != 0 || !oneOf(*match, "exact", "suffix") {
			return invalid(op, routesHelp)
		}
		request.Match = *match
		seen := visited(fs)
		if seen["expected-generation"] {
			request.ExpectedGeneration = expected
		}
		if args[0] == "add" {
			t := routeTarget{Node: *node}
			if seen["provider"] {
				t.Provider = provider
			}
			if !t.valid() || *permanent == (*ttl != "") {
				return invalid(op, "Specify a valid node, optional exact provider, and exactly one of --ttl or --permanent")
			}
			if *ttl != "" {
				d, e := time.ParseDuration(*ttl)
				if e != nil || d <= 0 || d > routeMaxTTL {
					return invalid(op, "TTL must be greater than zero and at most 365 days")
				}
				expires := time.Now().UTC().Add(d)
				request.ExpiresAt = &expires
			}
			request.Target = &t
			request.Replace = *replace
		}
	case "receipt":
		if len(args) < 2 || !routeHex32.MatchString(args[1]) {
			return invalid(op, "Provide the request ID from routes add/remove")
		}
		receiptID = args[1]
		if fs.Parse(args[2:]) != nil || fs.NArg() != 0 {
			return invalid(op, routesHelp)
		}
	default:
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
			return invalid(op, routesHelp)
		}
	}
	native, m, e := routeOpenForUser(*root)
	if e != nil {
		return failed(op, m.Device, e)
	}
	defer native.close()
	if args[0] == "list" {
		state, err := native.readState(m)
		if err != nil {
			return routeCommandFailure(op, err)
		}
		return verified(op, m.Device, state, fmt.Sprintf("%s: %d desired route leases, generation %d; traffic not verified", m.Device, len(state.Leases), state.Generation))
	}
	if args[0] == "receipt" {
		r, err := native.readReceipt(receiptID)
		if errors.Is(err, os.ErrNotExist) {
			if pending, readErr := native.readState(m); readErr == nil && pending.Pending != nil && pending.Pending.RequestID == receiptID {
				return routeAccepted(op, m.Device, receiptID)
			}
			name := "requests/req-" + receiptID + ".json"
			if info, readErr := native.root.Lstat(name); readErr == nil && info.Mode().IsRegular() && routeCheckAccess(native.native(name), m.Owner, routeOwnerRequest, false) {
				return routeAccepted(op, m.Device, receiptID)
			}
			return routeSubmissionUnknown(op, m.Device, receiptID, "No verified receipt exists yet; the request may be processing or unknown")
		}
		if err != nil || r.Device != m.Device {
			return routeCommandFailure(op, err)
		}
		return routeReceiptResult(op, r)
	}
	owner, ownerErr := routeCurrentOwner()
	if ownerErr != nil || owner != m.Owner {
		return failed(op, m.Device, failure("route_owner_mismatch", "Submit route requests as the provisioned local owner, not the privileged helper"))
	}
	request.Device = m.Device
	id, err := routeID()
	if err != nil {
		return failed(op, m.Device, failure("route_request_unavailable", "Cannot allocate a route request ID"))
	}
	request.RequestID = id
	if err = native.submit(request); err != nil {
		if errors.Is(err, errRouteRequestPublished) {
			return routeSubmissionUnknown(op, m.Device, id, "Request may have been queued; inspect its receipt before retrying")
		}
		return failed(op, m.Device, failure("route_request_unavailable", "Cannot safely submit the managed route request"))
	}
	deadline := time.NewTimer(a.timeout)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		r, err := native.readReceipt(id)
		if err == nil && r.Device == m.Device {
			return routeReceiptResult(op, r)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return routeSubmissionUnknown(op, m.Device, id, "Request was submitted, but its outcome receipt could not be verified")
		}
		select {
		case <-ctx.Done():
			return routeAccepted(op, m.Device, id)
		case <-deadline.C:
			return routeAccepted(op, m.Device, id)
		case <-tick.C:
		}
	}
}
func routeSubmissionUnknown(op, device, id, message string) result {
	r := failed(op, device, unknown("route_receipt_unknown", message+"; request ID "+id))
	r.Data = map[string]any{"requestId": id, "device": device, "trafficVerified": false}
	return r
}
func routeAccepted(op, device, id string) result {
	return result{Operation: op, Profile: device, State: "accepted", Data: map[string]any{"requestId": id, "device": device, "trafficVerified": false}, human: fmt.Sprintf("Native request %s queued; use routes receipt %s to read its outcome.", id, id)}
}
func routeReceiptResult(op string, r routeReceipt) result {
	if r.State == "verified" {
		human := fmt.Sprintf("Managed route request %s verified from Controller readback; traffic not tested.", r.RequestID)
		if r.Operation == "remove" && r.Data.Slot == "" {
			human = "No matching managed lease; no Controller change was made."
		}
		return verified(op, r.Device, r, human)
	}
	e := r.Error
	if e == nil {
		e = failure("route_request_failed", "Native managed route request did not complete")
	}
	if r.State == "unknown" {
		e.state = "unknown"
		e.exit = 4
	} else {
		e.state = "failed"
		e.exit = 1
	}
	res := failed(op, r.Device, e)
	res.Data = r
	return res
}

// Native's administrator stages exact inputs in processing or one private
// provision.<random> directory. A caller cannot nominate arbitrary files.
func routeStagedInput(native *routeFS, path, base string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != base {
		return "", errors.New("invalid staging input")
	}
	rel, e := filepath.Rel(native.path, path)
	if e != nil || !filepath.IsLocal(rel) {
		return "", errors.New("invalid staging path")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 2 && parts[0] == "processing" {
		return filepath.ToSlash(rel), nil
	}
	if len(parts) != 3 || parts[0] != "processing" || !strings.HasPrefix(parts[1], "provision.") || len(parts[1]) > 128 {
		return "", errors.New("invalid staging directory")
	}
	dir := strings.Join(parts[:2], "/")
	info, e := native.root.Lstat(dir)
	if e != nil || !info.IsDir() || !routeCheckAccess(native.native(dir), native.owner, routePrivate, true) {
		return "", errors.New("unsafe staging directory")
	}
	return filepath.ToSlash(rel), nil
}

func (a *application) routeProvision(op string, args []string) result {
	if !routePrivileged() {
		return failed(op, "", failure("route_privilege_required", "Run Native's administrator provisioning step; ordinary CLI cannot modify privileged route state"))
	}
	fs := commandFlags(op)
	root := fs.String("native-root", "", "Native root")
	manifest := fs.String("manifest", "", "protected manifest.input")
	owner := fs.String("owner", "", "authorized UID/SID")
	tokenFile := fs.String("controller-token-file", "", "protected token input")
	if fs.Parse(args) != nil || fs.NArg() != 0 || !routeValidOwner(*owner) || *manifest == "" {
		return invalid(op, routesHelp)
	}
	native, e := openRouteFS(*root, *owner)
	if e != nil {
		return routeCommandFailure(op, e)
	}
	defer native.close()
	manifestName, e := routeStagedInput(native, *manifest, "manifest.input")
	if e != nil {
		return invalid(op, "Manifest must be staged in Native's protected processing directory")
	}
	tokenName := ""
	if *tokenFile != "" {
		tokenName, e = routeStagedInput(native, *tokenFile, "controller-token.input")
		if e != nil || filepath.Dir(tokenName) != filepath.Dir(manifestName) {
			return invalid(op, "Protected token must be staged alongside the manifest")
		}
	}
	lock, e := native.lock()
	if e != nil {
		return failed(op, "", failure("route_busy", "Cannot acquire the native route state lock"))
	}
	defer lock.Close()
	b, e := native.read(manifestName, routeManifestLimit, routePrivate)
	if e != nil {
		return routeCommandFailure(op, e)
	}
	var m routeManifest
	if strictRouteJSON(b, &m) != nil || m.validate(false) != nil {
		return failed(op, "", failure("route_manifest_invalid", "Native route manifest violates the managed slot contract"))
	}
	m.Owner = *owner
	if e = native.verifyConfig(m, true); e != nil {
		return failed(op, m.Device, failure("route_config_mismatch", "Protected config.yaml.new does not match the Native route manifest; stage the matching rendered candidate before provisioning"))
	}
	state := newRouteState(m.Device)
	old, err := native.readManifest()
	if err == nil {
		if old.Owner != m.Owner || old.Device != m.Device || old.Controller != m.Controller {
			return failed(op, m.Device, failure("route_reprovision_conflict", "Existing Native route device, owner or Controller identity differs"))
		}
		state, e = native.readState(old)
		if e != nil {
			return routeCommandFailure(op, e)
		}
		if state.Pending != nil {
			return failed(op, m.Device, unknown("route_pending", "Complete the existing pending route operation before reprovisioning"))
		}
		for _, slot := range old.Slots {
			next, present := m.slot(slot.ID)
			if present && routeProviderEqual(slot.Provider, next.Provider) && slot.Group == next.Group && slot.RuleProvider == next.RuleProvider && slot.File == next.File {
				continue
			}
			if len(slotLeases(state, slot.ID)) > 0 {
				return failed(op, m.Device, failure("route_reprovision_conflict", "A leased slot changed; remove its lease and reconcile first"))
			}
			content, e := native.readSlot(slot)
			if e != nil || routeDigest(content) != routeDigest(routePayload(nil)) {
				return failed(op, m.Device, failure("route_reprovision_conflict", "An obsolete slot is not confirmed empty; reconcile first"))
			}
			delete(state.Observed, slot.ID)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		// Recover an interrupted first installation only if the state is
		// demonstrably fresh and has no desired or pending routes.
		if partial, e := native.readState(m); e == nil {
			if len(partial.Leases) != 0 || partial.Pending != nil || partial.Generation != 0 {
				return failed(op, m.Device, failure("route_reprovision_conflict", "Existing state has routes without a valid manifest"))
			}
			state = partial
		} else if !errors.Is(e, os.ErrNotExist) {
			return routeCommandFailure(op, e)
		}
	} else {
		return routeCommandFailure(op, err)
	}
	if e = state.validate(m); e != nil {
		return failed(op, m.Device, failure("route_reprovision_conflict", "A desired route would not be supported by the new slot manifest"))
	}
	for _, slot := range m.Slots {
		if _, e = native.readSlot(slot); errors.Is(e, os.ErrNotExist) {
			if e = native.writeSlot(slot, routePayload(nil)); e != nil {
				return routeCommandFailure(op, e)
			}
		} else if e != nil {
			return routeCommandFailure(op, e)
		}
	}
	if *tokenFile != "" {
		b, e = native.read(tokenName, 4096, routePrivate)
		if e != nil {
			return routeCommandFailure(op, e)
		}
		token := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
		if len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return failed(op, m.Device, failure("route_credential_invalid", "Protected Controller token is invalid"))
		}
		if e = native.write("controller-token", []byte(token), routePrivate); e != nil {
			return routeCommandFailure(op, e)
		}
	}
	if e = native.saveState(state); e != nil {
		return routeCommandFailure(op, e)
	}
	if e = native.writeJSON("manifest.json", m, routeReadOnly); e != nil {
		return routeCommandFailure(op, e)
	}
	return verified(op, m.Device, map[string]any{"device": m.Device, "slots": len(m.Slots), "generation": state.Generation, "currentTrafficVerified": false}, "Native route state and slot identities provisioned; no live Controller mutation.")
}

func routeReceiptFor(s routeState, p routePending, state string, e *commandError) routeReceipt {
	data := routeReceiptData{Slot: p.Slot}
	for _, l := range s.Leases {
		if l.Domain == p.Domain && l.Match == p.Match {
			v := l
			data.Lease = &v
			break
		}
	}
	if o, ok := s.Observed[p.Slot]; ok {
		data.GroupNow = o.GroupNow
		data.RuleCount = o.RuleCount
		data.FileSHA256 = o.FileSHA256
	}
	return routeReceipt{SchemaVersion: routeSchema, RequestID: p.RequestID, Device: s.Device, Generation: s.Generation, Operation: p.Operation, State: state, Data: data, Error: e, ObservedAt: time.Now().UTC()}
}

func routePendingVerified(s routeState, p routePending) bool {
	if p.Slot == "" {
		return p.Operation == "remove"
	}
	for _, id := range []string{p.Slot, p.PreviousSlot} {
		if id == "" {
			continue
		}
		o, ok := s.Observed[id]
		if !ok || o.Generation != s.Generation || !oneOf(o.State, "verified", "empty") {
			return false
		}
	}
	if p.Operation == "add" {
		for _, l := range s.Leases {
			if l.Domain == p.Domain && l.Match == p.Match {
				return true
			}
		}
		return false
	}
	return true
}

// A target may disappear after the request preflight. A verified empty local
// payload and observed zero provider count are enough to terminate the request
// as suspended, without pretending that its desired route was applied.
func routePendingSafelySuspended(s routeState, p routePending) bool {
	if p.Operation != "add" || p.Slot == "" {
		return false
	}
	o, ok := s.Observed[p.Slot]
	if !ok || o.Generation != s.Generation || !oneOf(o.State, "unknown", "pending") || o.Phase != "select" || o.RuleCount == nil || *o.RuleCount != 0 || o.FileSHA256 != routeDigest(routePayload(nil)) {
		return false
	}
	if p.PreviousSlot != "" {
		old, ok := s.Observed[p.PreviousSlot]
		if !ok || old.Generation != s.Generation || !oneOf(old.State, "verified", "empty") {
			return false
		}
	}
	for _, lease := range s.Leases {
		if lease.Domain == p.Domain && lease.Match == p.Match {
			return true
		}
	}
	return false
}

func routeCompletePending(native *routeFS, engine routeEngine, s *routeState, m routeManifest, ctx context.Context) *commandError {
	p := s.Pending
	if p == nil {
		return nil
	}
	// Commit receipt before removing pending state, so a crash cannot replay
	// a previously completed request. A terminal receipt is root-owned.
	if receipt, e := native.readReceipt(p.RequestID); e == nil && receipt.Device == m.Device && receipt.Operation == p.Operation && oneOf(receipt.State, "verified", "failed") {
		s.Pending = nil
		if e = native.saveState(*s); e != nil {
			return unknown("route_state_unavailable", "Cannot persist completed request")
		}
		_ = native.removeClaim(p.RequestID)
		return nil
	}
	e := engine.reconcile(ctx, s, m)
	if routePendingVerified(*s, *p) {
		if err := native.writeReceipt(routeReceiptFor(*s, *p, "verified", nil)); err != nil {
			return unknown("route_receipt_unavailable", "Applied route readback was verified, but receipt publication failed")
		}
		s.Pending = nil
		if err := native.saveState(*s); err != nil {
			return unknown("route_state_unavailable", "Cannot persist completed request")
		}
		_ = native.removeClaim(p.RequestID)
		return nil
	}
	if routePendingSafelySuspended(*s, *p) {
		slot, _ := m.slot(p.Slot)
		empty, err := native.readSlot(slot)
		if err == nil && routeDigest(empty) == routeDigest(routePayload(nil)) {
			suspended := failure("route_target_suspended", "Requested route target is unavailable; the provider is verified empty. The desired inactive lease can be removed or reconciled when the target returns")
			if native.writeReceipt(routeReceiptFor(*s, *p, "failed", suspended)) != nil {
				return unknown("route_receipt_unavailable", "Cannot publish suspended route receipt")
			}
			s.Pending = nil
			if native.saveState(*s) != nil {
				return unknown("route_state_unavailable", "Cannot persist suspended route")
			}
			_ = native.removeClaim(p.RequestID)
			return nil
		}
	}
	// A pending add may expire during an outage. Once the expired slot is
	// verified empty or restored to remaining leases, finish as expired.
	if p.Operation == "add" {
		found := false
		for _, l := range s.Leases {
			if l.Domain == p.Domain && l.Match == p.Match {
				found = true
			}
		}
		if !found && e == nil {
			expired := failure("route_expired", "The request expired before a complete route readback")
			if native.writeReceipt(routeReceiptFor(*s, *p, "failed", expired)) != nil {
				return unknown("route_receipt_unavailable", "Cannot publish expired request receipt")
			}
			s.Pending = nil
			if native.saveState(*s) != nil {
				return unknown("route_state_unavailable", "Cannot persist expired request")
			}
			_ = native.removeClaim(p.RequestID)
			return nil
		}
	}
	u := unknown("route_reconcile_pending", "Managed route request remains pending; inspect route state and reconcile")
	if e != nil && e.state == "unknown" {
		u = e
	}
	if native.writeReceipt(routeReceiptFor(*s, *p, "unknown", u)) != nil {
		return unknown("route_receipt_unavailable", "Cannot publish pending request receipt")
	}
	return u
}

func (a *application) routeReconcile(ctx context.Context, op string, args []string) result {
	if !routePrivileged() {
		return failed(op, "", failure("route_privilege_required", "Native's administrator reconciliation task must run this command"))
	}
	fs := commandFlags(op)
	root := fs.String("native-root", "", "Native root")
	offline := fs.Bool("offline", false, "pre-start empty")
	online := fs.Bool("online", false, "online reconciliation")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *offline == *online {
		return invalid(op, routesHelp)
	}
	native, m, e := routeOpenForUser(*root)
	if e != nil {
		return failed(op, m.Device, e)
	}
	defer native.close()
	lock, err := native.lock()
	if err != nil {
		return failed(op, m.Device, failure("route_busy", "Cannot acquire the native route state lock"))
	}
	defer lock.Close()
	state, err := native.readState(m)
	if err != nil {
		return routeCommandFailure(op, err)
	}
	configErr := native.verifyConfig(m, false)
	// Only prestart/offline clearing can use the verified staged candidate;
	// no live Controller mutation is allowed without the active file binding.
	if configErr != nil && *offline {
		configErr = native.verifyConfig(m, true)
	}
	if configErr != nil {
		return failed(op, m.Device, failure("route_config_mismatch", "Active Native config does not match the provisioned route manifest; reprovision the matching rendered configuration"))
	}
	now := time.Now().UTC()
	var expiredSlots []string
	for _, l := range state.Leases {
		if l.ExpiresAt != nil && !l.ExpiresAt.After(now) && !slices.Contains(expiredSlots, l.Slot) {
			expiredSlots = append(expiredSlots, l.Slot)
		}
	}
	if state.expire(now) {
		if native.saveState(state) != nil {
			return routeCommandFailure(op, errors.New("state write failed"))
		}
		// Remove expired local payloads even if the Controller is currently
		// unreachable. Runtime expiry remains unverified until readback.
		for _, id := range expiredSlots {
			slot, _ := m.slot(id)
			if native.writeSlot(slot, routePayload(nil)) != nil {
				return routeCommandFailure(op, errors.New("expired slot clear failed"))
			}
			state.Observed[id] = routeObservation{State: "pending", Generation: state.Generation, Phase: "clear", FileSHA256: routeDigest(routePayload(nil))}
		}
		if native.saveState(state) != nil {
			return routeCommandFailure(op, errors.New("state write failed"))
		}
	}
	engine := routeEngine{files: native}
	if *offline {
		if e = engine.offline(&state, m); e != nil {
			return failed(op, m.Device, e)
		}
		return verified(op, m.Device, state, "Managed slot files cleared before startup; runtime state not observed.")
	}
	controller, e := nativeRouteClient(native, m, a.timeout)
	if e != nil {
		return failed(op, m.Device, e)
	}
	defer controller.client.http.CloseIdleConnections()
	engine.controller = controller
	if state.Pending != nil {
		if e = routeCompletePending(native, engine, &state, m, ctx); e != nil {
			r := failed(op, m.Device, e)
			r.Data = state
			return r
		}
	}
	// Reconcile expiry, provider changes and restart independently of new
	// requests. An unavailable unrelated target does not authorize a broad
	// selector change or blind request replay.
	priorErr := engine.reconcile(ctx, &state, m)
	ids, err := native.requestIDs("processing")
	if err != nil {
		return routeCommandFailure(op, err)
	}
	more, err := native.requestIDs("requests")
	if err != nil {
		return routeCommandFailure(op, err)
	}
	ids = append(ids, more...)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 32 {
		ids = ids[:32]
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		b, claimErr := native.claim(id)
		if receipt, re := native.readReceipt(id); re == nil && receipt.Device == m.Device && oneOf(receipt.State, "verified", "failed") {
			_ = native.removeClaim(id)
			continue
		}
		r, parseErr := parseRouteRequest(b, m.Device, id, time.Now().UTC())
		if claimErr != nil || parseErr != nil {
			p := routePending{RequestID: id, Operation: "invalid"}
			if native.writeReceipt(routeReceiptFor(state, p, "failed", failure("route_request_invalid", "Claimed route request is not a valid bounded owner request"))) != nil {
				return routeCommandFailure(op, errors.New("receipt write failed"))
			}
			_ = native.removeClaim(id)
			continue
		}
		p := routePending{RequestID: id, Operation: r.Operation, Domain: r.Domain, Match: r.Match}
		// Plan on a detached candidate. Invalid target/slot/overlap must not
		// modify an existing desired lease before independent preflight.
		candidate := state
		candidate.Leases = slices.Clone(state.Leases)
		lease, pe := candidate.plan(m, r)
		if pe == nil && r.Operation == "add" {
			slot, _ := m.slot(lease.Slot)
			g, ge := controller.group(ctx, slot)
			if ge != nil {
				pe = ge
			} else {
				pe = controller.targetAvailable(ctx, slot, *r.Target, g)
			}
			if pe == nil {
				pe = controller.verifyLayout(ctx, m)
			}
		}
		if pe != nil {
			receiptState := "failed"
			if pe.state == "unknown" {
				receiptState = "unknown"
			}
			if native.writeReceipt(routeReceiptFor(state, p, receiptState, pe)) != nil {
				return routeCommandFailure(op, errors.New("receipt write failed"))
			}
			if receiptState == "failed" {
				_ = native.removeClaim(id)
			}
			continue
		}
		state = candidate
		if native.saveState(state) != nil {
			return routeCommandFailure(op, errors.New("desired state write failed"))
		}
		if e = routeCompletePending(native, engine, &state, m, ctx); e != nil {
			res := failed(op, m.Device, e)
			res.Data = state
			return res
		}
	}
	for _, slot := range m.Slots {
		o, ok := state.Observed[slot.ID]
		if !ok || o.Generation != state.Generation || !oneOf(o.State, "verified", "empty") {
			if priorErr == nil {
				priorErr = unknown("route_reconcile_pending", "One or more managed slots remain unverified")
			}
			res := failed(op, m.Device, priorErr)
			res.Data = state
			return res
		}
	}
	return verified(op, m.Device, state, "Managed route reconciliation completed; observed selector/provider state only, traffic not tested.")
}
