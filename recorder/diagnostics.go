package main

import (
	"sort"
	"time"
)

// Counts only the latest *originally timestamped* measurement per node for
// exactly one target. No new traffic, no diagnosis of account access from delay.
func (h *history) diagnose(provider, target, asOf string, freshSeconds int) Data {
	h.Lock()
	defer h.Unlock()
	end, _ := time.Parse(time.RFC3339Nano, asOf)
	since := timestamp(end.Add(-time.Duration(freshSeconds) * time.Second))
	var membership row
	latest := map[string]row{}
	streams := map[string]row{}
	var candidates []journalFrame
	for _, fm := range h.frames {
		if fm.min <= asOf && fm.kinds&(kindBit("provider")|kindBit("coverage")|kindBit("health")) != 0 {
			candidates = append(candidates, fm)
		}
	}
	err := h.walk(candidates, func(r row) error {
		if r.Observed > asOf {
			return nil
		}
		switch r.Kind {
		case "provider":
			if r.Data["provider"] == provider && r.Observed > membership.Observed {
				membership = r
			}
		case "coverage":
			s, _ := r.Data["stream"].(string)
			if r.Observed > streams[s].Observed {
				streams[s] = r
			}
		case "health":
			n, _ := r.Data["node"].(string)
			if r.Data["provider"] == provider && r.Data["target"] == target && r.At >= since && r.At <= asOf && r.At > latest[n].At {
				latest[n] = r
			}
		}
		return nil
	})
	membershipState := "observed"
	switch {
	case h.storageError || err != nil:
		membershipState = "journal_unavailable"
	case membership.Data["membershipIncomplete"] == true:
		membershipState = "incomplete"
	case membership.ID == "":
		membershipState = "unknown"
	case membership.Data["present"] == false:
		membershipState = "removed"
	case streams["providers"].Data["state"] != "ok":
		membershipState = "last_known"
	}
	if membershipState == "observed" {
		checked := streams["providers"].Observed
		if live := h.streams["providers"]; live.At <= asOf && live.At > checked {
			checked = live.At
		}
		tm, _ := time.Parse(time.RFC3339Nano, checked)
		if end.Sub(tm) > 6*time.Minute {
			membershipState = "last_known"
		}
	}
	var names []string
	_ = jsonUnmarshalStrings(membership.Data["members"], &names)
	ok, bad := 0, 0
	var evidence []string
	var unknown []string
	for _, n := range names {
		v, exists := latest[n]
		if !exists {
			unknown = append(unknown, n)
			continue
		}
		evidence = append(evidence, v.ID)
		if yes, _ := v.Data["success"].(bool); yes {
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
	for s, r := range streams {
		coverage[s] = Data{"state": r.Data["state"], "at": r.Observed, "reason": r.Data["reason"]}
	}
	return Data{"version": 1, "storageError": h.storageError || err != nil, "provider": provider, "target": target, "asOf": asOf, "freshSince": since, "classification": state, "memberCount": len(names), "membershipState": membershipState, "membershipObservedAt": membership.Observed, "passed": ok, "failed": bad, "unknown": unknown, "controllerCoverage": coverage, "detailDroppedThrough": h.oldestDropped, "evidenceIds": evidence, "interpretation": "A passive test endpoint result is not proof of provider-wide or AI-account availability; a connection chain is not an application response."}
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
