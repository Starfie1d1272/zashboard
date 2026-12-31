package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const rulesHelp = "zashboard rules list\nzashboard rules enable FINGERPRINT\nzashboard rules disable FINGERPRINT\n\nUse a fingerprint from rules list. Readback verifies observed state; the Controller has no atomic rule-update guard."

type ruleItem struct {
	Fingerprint string     `json:"fingerprint"`
	Index       *int       `json:"index,omitempty"`
	Type        string     `json:"type"`
	Payload     string     `json:"payload"`
	Proxy       string     `json:"proxy"`
	Size        *int       `json:"size,omitempty"`
	Extra       *ruleExtra `json:"extra,omitempty"`
}

type ruleExtra struct {
	Disabled  *bool  `json:"disabled,omitempty"`
	HitCount  uint64 `json:"hitCount"`
	HitAt     string `json:"hitAt,omitempty"`
	MissCount uint64 `json:"missCount"`
	MissAt    string `json:"missAt,omitempty"`
}

func getRules(ctx context.Context, c *controllerClient) ([]ruleItem, *commandError) {
	var response struct {
		Rules []ruleItem `json:"rules"`
	}
	if e := c.request(ctx, http.MethodGet, []string{"rules"}, nil, nil, &response); e != nil {
		return nil, e
	}
	if response.Rules == nil {
		return nil, unknown("invalid_rules", "Controller did not supply a rules array")
	}
	for i := range response.Rules {
		r := &response.Rules[i]
		if r.Type == "" || r.Proxy == "" || (r.Index != nil && *r.Index != i) {
			return nil, unknown("invalid_rules", "Controller returned incomplete or inconsistent rule identities")
		}
		// Extra fields and list position are deliberately not part of identity.
		identity, _ := json.Marshal([3]string{r.Type, r.Payload, r.Proxy})
		r.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(identity))
	}
	return response.Rules, nil
}

func (a *application) rulesCommand(ctx context.Context, args []string) result {
	if len(args) == 0 || !oneOf(args[0], "list", "enable", "disable") {
		return invalid("rules", rulesHelp)
	}
	op := "rules " + args[0]
	list := args[0] == "list"
	if (list && len(args) != 1) || (!list && len(args) != 2) {
		return invalid(op, rulesHelp)
	}
	if !list {
		if raw, err := hex.DecodeString(args[1]); err != nil || len(raw) != sha256.Size {
			return invalid(op, "Use the fingerprint printed by zashboard rules list")
		}
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	before, e := getRules(ctx, c)
	if e != nil {
		return failed(op, p.ID, e)
	}
	read := readEvidence{"GET", "/rules", "verified"}
	if list {
		for i := range before {
			r := &before[i]
			r.Type, r.Payload, r.Proxy = redactRuntimeString(r.Type, c.token), redactRuntimeString(r.Payload, c.token), redactRuntimeString(r.Proxy, c.token)
			if r.Extra != nil {
				r.Extra.HitAt = redactRuntimeString(r.Extra.HitAt, c.token)
				r.Extra.MissAt = redactRuntimeString(r.Extra.MissAt, c.token)
			}
		}
		var out strings.Builder
		fmt.Fprintf(&out, "%d rules", len(before))
		for _, r := range before {
			state := "state unavailable"
			if r.Extra != nil && r.Extra.Disabled != nil {
				state = "enabled"
				if *r.Extra.Disabled {
					state = "disabled"
				}
			}
			fmt.Fprintf(&out, "\n%s  %q %q → %q (%s)", r.Fingerprint, r.Type, r.Payload, r.Proxy, state)
		}
		result := verified(op, p.ID, map[string]any{"rules": before}, out.String())
		result.Evidence = []readEvidence{read}
		return result
	}

	fingerprint := strings.ToLower(args[1])
	index := -1
	for i, r := range before {
		if r.Fingerprint == fingerprint {
			if index >= 0 {
				return failed(op, p.ID, failure("ambiguous_rule", "Multiple rules have this identity; no rule was changed"))
			}
			index = i
		}
	}
	if index < 0 {
		return failed(op, p.ID, failure("rule_not_found", "Rule fingerprint is absent from the current snapshot; list rules again"))
	}
	target := before[index]
	if target.Index == nil || target.Extra == nil || target.Extra.Disabled == nil {
		return failed(op, p.ID, unsupported("The Controller does not expose this rule’s index and writable disabled state"))
	}
	disabled := args[0] == "disable"
	data := map[string]any{"fingerprint": fingerprint, "index": index, "disabled": disabled, "writeSent": *target.Extra.Disabled != disabled}
	if *target.Extra.Disabled == disabled {
		result := verified(op, p.ID, data, "Rule already has the requested state; no write sent.")
		result.Evidence = []readEvidence{read}
		return result
	}

	if e = c.request(ctx, http.MethodPatch, []string{"rules", "disable"}, nil, map[int]bool{index: disabled}, nil); e != nil {
		return failed(op, p.ID, runtimeMutationError(e, "Rule changes are not available on this Controller"))
	}
	evidence := []readEvidence{read, {"PATCH", "/rules/disable", "accepted"}}
	after, e := getRules(ctx, c)
	if e != nil {
		result := failed(op, p.ID, unknown("rule_readback", "Controller accepted the request, but rule readback was unavailable; list rules before retrying"))
		result.Evidence = evidence
		return result
	}
	evidence = append(evidence, read)
	if !rulesMatchExceptTarget(before, after, index) {
		result := failed(op, p.ID, unknown("rules_changed", "Rules changed during the operation; the Controller does not support atomic index updates. List rules before retrying"))
		result.Evidence = evidence
		return result
	}
	if after[index].Index == nil || after[index].Extra == nil || after[index].Extra.Disabled == nil || *after[index].Extra.Disabled != disabled {
		result := failed(op, p.ID, unknown("rule_unconfirmed", "Controller accepted the request, but readback did not show the requested state"))
		result.Evidence = evidence
		return result
	}
	result := verified(op, p.ID, data, "Observed the requested rule state in readback.")
	result.Evidence = evidence
	return result
}

func rulesMatchExceptTarget(before, after []ruleItem, target int) bool {
	if len(before) != len(after) {
		return false
	}
	for i := range before {
		x, y := before[i], after[i]
		if x.Fingerprint != y.Fingerprint || (x.Index == nil) != (y.Index == nil) {
			return false
		}
		if i == target {
			continue
		}
		var xDisabled, yDisabled *bool
		if x.Extra != nil {
			xDisabled = x.Extra.Disabled
		}
		if y.Extra != nil {
			yDisabled = y.Extra.Disabled
		}
		if (xDisabled == nil) != (yDisabled == nil) || (xDisabled != nil && *xDisabled != *yDisabled) {
			return false
		}
	}
	return true
}
