package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

const connectionsHelp = "zashboard connections list [FILTERS]\nzashboard connections watch [--duration 10s] [--limit 10] [--interval 1s]\nzashboard connections close ID [ID ...] | --all | FILTERS\nzashboard connections penalize ID\n\nFilters: --host TEXT --sniff-host TEXT --source-ip IP --destination-ip IP --process TEXT --rule TEXT --chain EXACT_NAME --match TEXT --regex PATTERN. All specified filters must match; TEXT is a literal case-insensitive substring, IP and chain exact. --regex is explicit Go RE2 (case-sensitive unless (?i)). Filtered lists report matchedTargets and totalActiveConnections; byte totals still refer to the Controller. Filtered close uses a fixed current snapshot, never the global close endpoint.\n\nSmart penalize requests a penalty and disconnects the named active Smart connection. The penalty’s learned effect is not verified."

var connectionID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

type connectionIdentity struct {
	ID          string   `json:"id"`
	Chains      []string `json:"chains"`
	Rule        string   `json:"rule"`
	RulePayload string   `json:"rulePayload"`
	Metadata    struct {
		SmartTarget   string `json:"smartTarget"`
		Host          string `json:"host"`
		DestinationIP string `json:"destinationIP"`
		SniffHost     string `json:"sniffHost"`
		SourceIP      string `json:"sourceIP"`
		Process       string `json:"process"`
		ProcessPath   string `json:"processPath"`
	} `json:"metadata"`
}

type connectionSnapshot struct {
	Connections json.RawMessage `json:"connections"`
	entries     []connectionIdentity
	normalized  json.RawMessage
}

func parseConnections(raw json.RawMessage) (connectionSnapshot, *commandError) {
	var snap connectionSnapshot
	if json.Unmarshal(raw, &snap) != nil || snap.Connections == nil ||
		json.Unmarshal(snap.Connections, &snap.entries) != nil {
		return snap, unknown("invalid_connections", "Controller did not supply a usable connections snapshot")
	}
	// Mihomo encodes a nil tracker slice as null. Keep the CLI collection
	// iterable when there are no connections, without discarding other fields.
	snap.normalized = raw
	if snap.entries == nil {
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil {
			return snap, unknown("invalid_connections", "Controller did not supply a usable connections snapshot")
		}
		object["connections"] = json.RawMessage("[]")
		var err error
		snap.normalized, err = json.Marshal(object)
		if err != nil {
			return snap, unknown("invalid_connections", "Could not normalize the connections snapshot")
		}
	}
	ids := make(map[string]bool, len(snap.entries))
	for _, item := range snap.entries {
		if item.ID == "" || ids[item.ID] {
			return snap, unknown("invalid_connections", "Controller returned missing or duplicate connection IDs")
		}
		ids[item.ID] = true
	}
	return snap, nil
}

func getConnections(ctx context.Context, c *controllerClient) (json.RawMessage, connectionSnapshot, *commandError) {
	var raw json.RawMessage
	if e := c.request(ctx, http.MethodGet, []string{"connections"}, nil, nil, &raw); e != nil {
		return nil, connectionSnapshot{}, e
	}
	snapshot, e := parseConnections(raw)
	return snapshot.normalized, snapshot, e
}

func (a *application) connectionsCommand(ctx context.Context, args []string) result {
	if len(args) == 0 || !oneOf(args[0], "list", "watch", "close", "penalize") {
		return invalid("connections", connectionsHelp)
	}
	op := "connections " + args[0]
	if args[0] == "watch" {
		return a.watchCommand(ctx, "connections", args[1:])
	}
	if args[0] == "list" && len(args) > 1 ||
		args[0] == "close" && (len(args) > 2 || len(args) == 2 && strings.HasPrefix(args[1], "--") && args[1] != "--all") {
		return a.connectionSelectionCommand(ctx, args)
	}
	list, penalize := args[0] == "list", args[0] == "penalize"
	if (list && len(args) != 1) || (!list && len(args) != 2) {
		return invalid(op, connectionsHelp)
	}
	id, all := "", false
	if !list {
		id = args[1]
		all = id == "--all" && !penalize
		if !all && (!connectionID.MatchString(id) || strings.HasPrefix(id, "-")) {
			return invalid(op, connectionsHelp)
		}
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	raw, before, e := getConnections(ctx, c)
	if e != nil {
		return failed(op, p.ID, e)
	}
	read := readEvidence{"GET", "/connections", "verified"}
	if list {
		var out strings.Builder
		fmt.Fprintf(&out, "%d active connections", len(before.entries))
		for _, entry := range before.entries {
			destination := entry.Metadata.Host
			if destination == "" {
				destination = entry.Metadata.DestinationIP
			}
			fmt.Fprintf(&out, "\n%q", redactRuntimeString(entry.ID, c.token))
			if destination != "" {
				fmt.Fprintf(&out, "  %q", redactRuntimeString(destination, c.token))
			}
		}
		result := verified(op, p.ID, safeRuntimeJSON(raw, c.token), out.String())
		result.Evidence = []readEvidence{read}
		return result
	}

	targets := make(map[string]bool)
	smartTarget := ""
	for _, entry := range before.entries {
		if all || entry.ID == id {
			targets[entry.ID] = true
		}
		if entry.ID == id {
			smartTarget = entry.Metadata.SmartTarget
		}
	}
	evidence := []readEvidence{read}
	data := map[string]any{"observedTargets": len(targets)}
	if all {
		data["scope"] = "all"
	} else {
		data["scope"] = "id"
		data["id"] = redactRuntimeString(id, c.token)
	}
	if len(targets) == 0 {
		if penalize {
			result := failed(op, p.ID, failure("connection_not_found", "Connection is not active; no Smart penalty was requested"))
			result.Evidence = evidence
			return result
		}
		data["remainingTargets"], data["writeSent"] = 0, false
		result := verified(op, p.ID, data, "No matching active connections; no write sent.")
		result.Evidence = evidence
		return result
	}

	path := []string{"connections"}
	route := "/connections"
	if penalize {
		var weights struct {
			Weights map[string]json.RawMessage `json:"weights"`
		}
		if e := c.request(ctx, http.MethodGet, []string{"group", "weights"}, nil, nil, &weights); e != nil {
			if e.HTTPStatus == http.StatusNotFound || e.HTTPStatus == http.StatusMethodNotAllowed {
				e = unsupported("Smart group weights are not available; no penalty was requested")
			} else if e.HTTPStatus == http.StatusServiceUnavailable {
				e = unknown("smart_unavailable", "Smart cache is unavailable; no penalty was requested")
			}
			return failed(op, p.ID, e)
		}
		if weights.Weights == nil {
			return failed(op, p.ID, unknown("smart_unconfirmed", "Controller did not provide Smart capability evidence; no penalty was requested"))
		}
		evidence = append(evidence, readEvidence{"GET", "/group/weights", "verified"})
		if smartTarget == "" {
			result := failed(op, p.ID, failure("not_smart_connection", "The target has no Smart routing evidence; no penalty was requested"))
			result.Evidence = evidence
			return result
		}
		path, route = append(path, "smart", id), "/connections/smart/{id}"
	} else if !all {
		path, route = append(path, id), "/connections/{id}"
	}
	if e = c.request(ctx, http.MethodDelete, path, nil, nil, nil); e != nil {
		result := failed(op, p.ID, runtimeMutationError(e, "The Controller does not expose the requested connection operation"))
		result.Evidence = evidence
		return result
	}
	evidence = append(evidence, readEvidence{"DELETE", route, "accepted"})
	_, after, e := getConnections(ctx, c)
	if e != nil {
		result := failed(op, p.ID, unknown("connection_readback", "Controller accepted the request, but the connection snapshot could not be read back"))
		result.Evidence = evidence
		result.Data = data
		return result
	}
	evidence = append(evidence, read)
	remaining, other := 0, 0
	for _, entry := range after.entries {
		if targets[entry.ID] {
			remaining++
		} else {
			other++
		}
	}
	data["remainingTargets"], data["writeSent"] = remaining, true
	if all {
		data["otherActiveConnections"] = other
	}
	if remaining > 0 {
		result := failed(op, p.ID, unknown("connections_still_active", "Controller accepted the request, but targeted connections remain active in readback"))
		result.Data, result.Evidence = data, evidence
		return result
	}
	if penalize {
		data["penaltyEffect"] = "unverified"
		return result{Operation: op, Profile: p.ID, State: "accepted", Data: data, Evidence: evidence,
			human: "Smart penalty request accepted; the connection is absent in readback. Learned effect is unverified."}
	}
	human := fmt.Sprintf("%d targeted connections absent in readback.", len(targets))
	if all && other > 0 {
		human += fmt.Sprintf(" %d newer or other connections are active.", other)
	}
	result := verified(op, p.ID, data, human)
	result.Evidence = evidence
	return result
}

func runtimeMutationError(e *commandError, unsupportedMessage string) *commandError {
	if e.HTTPStatus == http.StatusNotFound || e.HTTPStatus == http.StatusMethodNotAllowed {
		out := unsupported(unsupportedMessage)
		out.HTTPStatus = e.HTTPStatus
		return out
	}
	if e.HTTPStatus >= 500 {
		out := unknown("mutation_unconfirmed", "Controller returned a server error; the effect is unknown. Read back state before retrying")
		out.HTTPStatus = e.HTTPStatus
		return out
	}
	return e
}
