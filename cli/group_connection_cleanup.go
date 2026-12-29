package main

import (
	"context"
	"fmt"
	"strings"
)

type groupConnectionCleanup struct {
	State  string                `json:"state"`
	Reason string                `json:"reason"`
	Batch  *connectionCloseBatch `json:"batch,omitempty"`
	Error  *commandError         `json:"error,omitempty"`
}

// Preserve the existing group-selection result contract and report the
// optional closure separately. A cleanup failure cannot erase a verified
// selection or imply that the caller should repeat that mutation.
func withGroupCleanup(r result, cleanup groupConnectionCleanup) result {
	data, ok := r.Data.(map[string]any)
	if !ok {
		data = map[string]any{}
	}
	data["selectionState"] = r.State
	if cleanup.State == "not_sent" && cleanup.Reason != "selection_not_verified" {
		data["selectionState"] = "not_sent"
	}
	data["connectionCleanup"] = cleanup
	r.Data = data
	return r
}
func groupCleanupPartial(r result, reason string, batch *connectionCloseBatch, e *commandError) result {
	r = withGroupCleanup(r, groupConnectionCleanup{State: "unknown", Reason: reason, Batch: batch, Error: e})
	r.State = "partial"
	r.Error = &commandError{Code: "group_cleanup_incomplete", Message: "Group selection was verified, but old-connection cleanup was not fully confirmed. Inspect the cleanup receipt; do not blindly repeat the selection.", state: "partial", exit: 4}
	return r
}

func selectGroupWithOldConnections(ctx context.Context, c *controllerClient, op, id string, args []string, before proxyResource, attempt *groupOperationAttempt) result {
	if e := validateGroupMutation(args, before); e != nil {
		return withGroupCleanup(failed(op, id, e), groupConnectionCleanup{State: "not_sent", Reason: "selection_not_sent"})
	}
	evidence := []readEvidence{{"GET", "/group/{group}", "verified"}}
	want := args[2]
	previousSelection, field := before.Fixed, "fixed"
	if before.Type == "Selector" {
		previousSelection, field = before.Now, "now"
	}
	if previousSelection != nil && *previousSelection == want {
		data := map[string]any{"group": before, "observedField": field, "requested": want, "trafficRouteVerified": false, "selectionChanged": false}
		r := verified(op, id, data, "Policy selection already matches; no group write or connection closure sent.")
		r.Evidence = evidence
		return withGroupCleanup(r, groupConnectionCleanup{State: "skipped", Reason: "selection_already_matches"})
	}
	if before.Now == nil || *before.Now == "" {
		r := failed(op, id, unknown("previous_member_unknown", "Controller did not report the current group member; no selection or cleanup was sent"))
		r.Evidence = evidence
		return withGroupCleanup(r, groupConnectionCleanup{State: "not_sent", Reason: "previous_member_unknown"})
	}

	// If the effective member already matches, pinning an automatic group may
	// still be meaningful, but there is no old route to disconnect.
	var snapshot connectionSnapshot
	var ids []string
	captured := *before.Now != want
	if captured {
		_, s, e := getConnections(ctx, c)
		if e != nil {
			r := failed(op, id, e)
			r.Evidence = append(evidence, readEvidence{"GET", "/connections", e.state})
			return withGroupCleanup(r, groupConnectionCleanup{State: "not_sent", Reason: "preselection_snapshot_unavailable"})
		}
		evidence = append(evidence, readEvidence{"GET", "/connections", "verified"})
		for _, entry := range s.entries {
			if len(entry.Chains) == 0 {
				r := failed(op, id, unknown("connection_scope_unknown", "A current connection lacks chain attribution; no selection or cleanup was sent"))
				r.Evidence = evidence
				return withGroupCleanup(r, groupConnectionCleanup{State: "not_sent", Reason: "preselection_attribution_unavailable"})
			}
		}
		ids = connectionSnapshotIDs(s, connectionFilter{chain: before.Name})
		for _, target := range ids {
			if !connectionID.MatchString(target) || strings.HasPrefix(target, "-") {
				r := failed(op, id, unknown("invalid_connection_targets", "Snapshot contains an invalid target ID; no selection or cleanup was sent"))
				r.Evidence = evidence
				return withGroupCleanup(r, groupConnectionCleanup{State: "not_sent", Reason: "preselection_invalid_target"})
			}
		}
		snapshot = s
	}

	r := mutateGroup(ctx, c, op, id, args, before, attempt)
	if ev, ok := r.Evidence.([]readEvidence); ok {
		evidence = append(evidence, ev...)
	}
	r.Evidence = evidence
	if r.State != "verified" {
		return withGroupCleanup(r, groupConnectionCleanup{State: "not_sent", Reason: "selection_not_verified"})
	}
	data, ok := r.Data.(map[string]any)
	if !ok {
		return groupCleanupPartial(r, "member_readback_unknown", nil, unknown("member_readback_unknown", "Selection readback did not contain the effective member"))
	}
	after, ok := data["group"].(proxyResource)
	data["selectionChanged"] = true
	if !ok || after.Now == nil || *after.Now == "" {
		return groupCleanupPartial(r, "member_readback_unknown", nil, unknown("member_readback_unknown", "Selection was verified, but Controller did not report the effective member"))
	}
	if *after.Now == *before.Now {
		data["memberChanged"] = false
		r.human += "; effective member unchanged, no old connections closed."
		return withGroupCleanup(r, groupConnectionCleanup{State: "skipped", Reason: "effective_member_unchanged"})
	}
	if *after.Now != want || !captured {
		return groupCleanupPartial(r, "member_readback_mismatch", nil, unknown("member_readback_mismatch", "Effective member did not match the requested change; no connections were closed"))
	}
	data["memberChanged"] = true
	batch, e := closeObservedConnections(ctx, c, snapshot, ids)
	if batch.WriteSent {
		evidence = append(evidence, readEvidence{"DELETE", "/connections/{id}", "attempted"})
	}
	if batch.ObservedTargets > 0 {
		state := "verified"
		if batch.RemainingTargets == nil {
			state = "unknown"
		}
		evidence = append(evidence, readEvidence{"GET", "/connections", state})
	}
	r.Evidence = evidence
	if e != nil {
		return groupCleanupPartial(r, "old_connection_readback_incomplete", &batch, e)
	}
	reason := "old_snapshot_absent"
	if batch.ObservedTargets == 0 {
		reason = "no_old_group_connections"
		r.human += "; no old group connections matched."
	} else {
		r.human += fmt.Sprintf("; %d old snapshot connection IDs are absent in readback (see individual request outcomes).", batch.ObservedTargets)
	}
	return withGroupCleanup(r, groupConnectionCleanup{State: "verified", Reason: reason, Batch: &batch})
}
