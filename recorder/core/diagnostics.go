package recorder

import (
	"context"
	"math"
	"sort"
	"time"
)

// Counts only the latest *originally timestamped* measurement per node for
// exactly one target. No new traffic, no diagnosis of account access from delay.
func (h *history) diagnose(provider, target, asOf string, freshSeconds int) Data {
	return h.diagnoseContext(context.Background(), provider, target, asOf, freshSeconds)
}
func (h *history) diagnoseContext(ctx context.Context, provider, target, asOf string, freshSeconds int) Data {
	view, release, e := h.snapshot(ctx)
	if e != nil {
		return Data{"version": 1, "storageError": true, "provider": provider, "target": target, "asOf": asOf, "membershipState": "journal_unavailable", "classification": "insufficient_coverage"}
	}
	defer release()
	return view.diagnoseSnapshot(ctx, provider, target, asOf, freshSeconds)
}

func (h *history) diagnoseSnapshot(ctx context.Context, provider, target, asOf string, freshSeconds int) Data {
	end, _ := time.Parse(time.RFC3339Nano, asOf)
	since := timestamp(end.Add(-time.Duration(freshSeconds) * time.Second))
	var membership row
	streams := map[string]stream{}
	scan := &journalScanBudget{ctx: ctx, bytes: math.MaxInt64, frames: math.MaxInt}
	newest := func(kind string, filters map[string]string) (row, error) {
		events, _, e := h.pageFile(h.reader, "", asOf, kind, "", 1, filters, false, kindBit(kind), scan)
		if e != nil || len(events) == 0 {
			return row{}, e
		}
		return row{Event: events[0]}, nil
	}
	membership, err := newest("provider", map[string]string{"provider": provider})
	// Each stream is a latest-state lookup, not a replay of all 90 days.
	// An absent live stream is absent from the rebuilt retained history.
	for _, key := range []string{"version", "proxies", "providers", "connections", "journal", "health-retention"} {
		if err != nil {
			break
		}
		if _, ok := h.streams[key]; !ok {
			continue
		}
		var r row
		r, err = newest("coverage", map[string]string{"stream": key})
		if r.ID != "" {
			state, _ := r.Data["state"].(string)
			reason, _ := r.Data["reason"].(string)
			streams[key] = stream{state, r.Observed, reason}
		}
	}
	membershipState := "observed"
	switch {
	case h.storageError || h.indexError != nil || err != nil:
		membershipState = "journal_unavailable"
	case membership.Data["membershipIncomplete"] == true:
		membershipState = "incomplete"
	case membership.ID == "":
		membershipState = "unknown"
	case membership.Data["present"] == false:
		membershipState = "removed"
	case streams["providers"].State != "ok":
		membershipState = "last_known"
	}
	if membershipState == "observed" {
		checked := streams["providers"].At
		if live := h.streams["providers"]; live.At <= asOf && live.At > checked {
			checked = live.At
		}
		tm, _ := time.Parse(time.RFC3339Nano, checked)
		if end.Sub(tm) > 6*time.Minute {
			membershipState = "last_known"
		}
	}
	if membershipState == "observed" && h.oldestDropped != "" && membership.Observed <= h.oldestDropped {
		membershipState = "retention_incomplete"
	}
	var names []string
	_ = jsonUnmarshalStrings(membership.Data["members"], &names)
	memberCount := len(names)
	membershipObserved := membership.Observed
	membership.Data = nil
	limit := 32768
	if h.budget <= 8<<20 {
		limit = 8192
	}
	if len(names) > limit {
		names = append([]string(nil), names[:limit]...)
		membershipState = "incomplete_query_limit"
	}
	memberSet := map[string]bool{}
	for _, n := range names {
		if memberSet[n] {
			membershipState = "incomplete_duplicate_members"
		}
		memberSet[n] = true
	}
	// Retain only compact evidence for members in the actual denominator,
	// not entire historical row maps for arbitrary node names.
	type healthPoint struct {
		at, observed, id string
		success          bool
	}
	latest := map[string]healthPoint{}
	if err == nil {
		err = h.walkMatching(ctx, func(fm journalFrame) bool {
			return fm.min <= asOf && fm.kinds&kindBit("health") != 0 && fm.healthMaxAt >= since && fm.healthMinAt <= asOf
		}, func(r row) error {
			if r.Kind != "health" || r.Observed > asOf {
				return nil
			}
			n, _ := r.Data["node"].(string)
			if memberSet[n] && r.Data["provider"] == provider && r.Data["target"] == target && r.At >= since && r.At <= asOf && r.At > latest[n].at {
				yes, _ := r.Data["success"].(bool)
				latest[n] = healthPoint{r.At, r.Observed, r.ID, yes}
			}
			return nil
		}, kindBit("health"))
	}
	if err != nil {
		membershipState = "journal_unavailable"
	}
	ok, bad := 0, 0
	var evidence, unknown []string
	healthRetentionIncomplete := false
	windowCrossesRetention := h.oldestDropped != "" && since <= h.oldestDropped
	for _, n := range names {
		v, exists := latest[n]
		if windowCrossesRetention && (!exists || v.at <= h.oldestDropped || v.observed <= h.oldestDropped) {
			healthRetentionIncomplete = true
		}
		if !exists {
			unknown = append(unknown, n)
			continue
		}
		evidence = append(evidence, v.id)
		if v.success {
			ok++
		} else {
			bad++
		}
	}
	sort.Strings(unknown)
	sort.Strings(evidence)
	state := "insufficient_coverage"
	switch {
	case membershipState == "removed":
		state = "provider_removed"
	case membershipState != "observed":
		state = "insufficient_membership_coverage"
	case healthRetentionIncomplete:
		state = "insufficient_retention_coverage"
	case ok > 0 && bad > 0:
		state = "mixed_test_results"
	case len(names) > 0 && bad == len(names):
		state = "all_members_failed_this_target"
	case len(names) > 0 && ok == len(names):
		state = "all_members_passed_this_target"
	case ok > 0:
		state = "some_members_passed"
	case bad > 0:
		state = "some_members_failed"
	}
	coverage := Data{}
	for key, v := range streams {
		coverage[key] = Data{"state": v.State, "at": v.At, "reason": v.Reason}
	}
	return Data{"version": 1, "storageError": h.storageError || h.indexError != nil || err != nil, "provider": provider, "target": target, "asOf": asOf, "freshSince": since, "classification": state, "memberCount": memberCount, "membershipState": membershipState, "membershipObservedAt": membershipObserved, "passed": ok, "failed": bad, "unknown": unknown, "membersOmittedByQueryLimit": memberCount - len(names), "controllerCoverage": coverage, "detailDroppedThrough": h.oldestDropped, "healthRetentionIncomplete": healthRetentionIncomplete, "evidenceIds": evidence, "interpretation": "A passive test endpoint result is not proof of provider-wide or AI-account availability; a connection chain is not an application response."}
}
func jsonUnmarshalStrings(v any, out *[]string) bool {
	switch a := v.(type) {
	case []string:
		*out = a
		return true
	case []any:
		for _, x := range a {
			if s, ok := x.(string); ok {
				*out = append(*out, s)
			}
		}
		return true
	}
	return false
}
