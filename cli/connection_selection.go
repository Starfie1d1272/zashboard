package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type connectionFilter struct {
	host, sniffHost, destinationIP, sourceIP, process, rule, chain, match string
	regex                                                                 *regexp.Regexp
}

func parseConnectionFilter(args []string) (connectionFilter, *commandError) {
	var f connectionFilter
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		key, _, inline := strings.Cut(args[i], "=")
		key = strings.TrimLeft(key, "-")
		if seen[key] {
			return f, usage("Connection filter options must not be repeated")
		}
		seen[key] = true
		if !inline {
			i++
		}
	}
	fs := commandFlags("connections")
	fs.StringVar(&f.host, "host", "", "literal case-insensitive host substring")
	fs.StringVar(&f.sniffHost, "sniff-host", "", "literal case-insensitive sniffed host substring")
	fs.StringVar(&f.destinationIP, "destination-ip", "", "exact destination IP")
	fs.StringVar(&f.sourceIP, "source-ip", "", "exact source IP")
	fs.StringVar(&f.process, "process", "", "literal process name/path substring")
	fs.StringVar(&f.rule, "rule", "", "literal rule type/payload substring")
	fs.StringVar(&f.chain, "chain", "", "exact policy chain name")
	fs.StringVar(&f.match, "match", "", "literal case-insensitive text across connection fields")
	pattern := fs.String("regex", "", "explicit Go regular expression across connection fields (case-sensitive unless (?i))")
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		return f, usage(connectionsHelp)
	}
	invalid := false
	fs.Visit(func(v *flag.Flag) {
		if strings.TrimSpace(v.Value.String()) == "" {
			invalid = true
		}
	})
	if invalid {
		return f, usage("Connection filters cannot be empty")
	}
	for _, value := range []string{f.destinationIP, f.sourceIP} {
		if value != "" {
			if _, err := netip.ParseAddr(value); err != nil {
				return f, usage("Source and destination IP filters require an exact valid IP address")
			}
		}
	}
	if *pattern != "" {
		var err error
		f.regex, err = regexp.Compile(*pattern)
		if err != nil {
			return f, usage("Invalid --regex pattern")
		}
	}
	return f, nil
}

func (f connectionFilter) active() bool {
	return f.host != "" || f.sniffHost != "" || f.destinationIP != "" || f.sourceIP != "" ||
		f.process != "" || f.rule != "" || f.chain != "" || f.match != "" || f.regex != nil
}

func connectionTextContains(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func connectionIPMatches(value, wanted string) bool {
	if wanted == "" {
		return true
	}
	a, e := netip.ParseAddr(value)
	b, e2 := netip.ParseAddr(wanted)
	return e == nil && e2 == nil && a.Unmap() == b.Unmap()
}

func (f connectionFilter) matches(c connectionIdentity) bool {
	m := c.Metadata
	host := m.Host
	if host == "" {
		host = m.SniffHost
	}
	if host == "" {
		host = m.DestinationIP
	}
	rule := c.Rule
	if c.RulePayload != "" {
		rule += ": " + c.RulePayload
	}
	if !connectionTextContains(host, f.host) || !connectionTextContains(m.SniffHost, f.sniffHost) ||
		!connectionIPMatches(m.DestinationIP, f.destinationIP) || !connectionIPMatches(m.SourceIP, f.sourceIP) ||
		!(connectionTextContains(m.Process, f.process) || connectionTextContains(m.ProcessPath, f.process)) ||
		!connectionTextContains(rule, f.rule) || (f.chain != "" && !slices.Contains(c.Chains, f.chain)) {
		return false
	}
	fields := append([]string{m.Host, m.SniffHost, m.DestinationIP, m.SourceIP, m.Process, m.ProcessPath, rule}, c.Chains...)
	if f.match != "" && !slices.ContainsFunc(fields, func(s string) bool { return connectionTextContains(s, f.match) }) {
		return false
	}
	if f.regex != nil && !slices.ContainsFunc(fields, f.regex.MatchString) {
		return false
	}
	return true
}

func connectionSnapshotIDs(s connectionSnapshot, f connectionFilter) []string {
	out := make([]string, 0, len(s.entries))
	for _, entry := range s.entries {
		if f.matches(entry) {
			out = append(out, entry.ID)
		}
	}
	return out
}

func filteredConnectionSnapshot(s connectionSnapshot, f connectionFilter) (json.RawMessage, *commandError) {
	var rows []json.RawMessage
	var object map[string]json.RawMessage
	if json.Unmarshal(s.Connections, &rows) != nil || len(rows) != len(s.entries) || json.Unmarshal(s.normalized, &object) != nil {
		return nil, unknown("invalid_connections", "Could not project the selected connection snapshot")
	}
	selected := make([]json.RawMessage, 0)
	for i, entry := range s.entries {
		if f.matches(entry) {
			selected = append(selected, rows[i])
		}
	}
	object["connections"], _ = json.Marshal(selected)
	object["totalActiveConnections"], _ = json.Marshal(len(s.entries))
	object["matchedTargets"], _ = json.Marshal(len(selected))
	raw, err := json.Marshal(object)
	if err != nil {
		return nil, unknown("invalid_connections", "Could not encode selected connection snapshot")
	}
	return raw, nil
}

type connectionCloseReceipt struct {
	ID      string        `json:"id"`
	Request string        `json:"request"`
	Effect  string        `json:"effect"`
	Error   *commandError `json:"error,omitempty"`
}

type connectionCloseBatch struct {
	ObservedTargets  int                      `json:"observedTargets"`
	RequestsSent     int                      `json:"requestsSent"`
	WriteSent        bool                     `json:"writeSent"`
	RemainingTargets *int                     `json:"remainingTargets,omitempty"`
	Items            []connectionCloseReceipt `json:"items"`
}

// Close only the explicit IDs in the pre-operation snapshot, never a new
// matching connection or the global collection. Shared by filtered close and
// opt-in group selection cleanup. Four bounded workers, one final GET.
func closeObservedConnections(ctx context.Context, c *controllerClient, before connectionSnapshot, ids []string) (connectionCloseBatch, *commandError) {
	out := connectionCloseBatch{Items: make([]connectionCloseReceipt, len(ids))}
	present := make(map[string]bool, len(before.entries))
	for _, item := range before.entries {
		present[item.ID] = true
	}
	seen := map[string]bool{}
	var indices []int
	for i, id := range ids {
		if !connectionID.MatchString(id) || strings.HasPrefix(id, "-") || seen[id] {
			return connectionCloseBatch{Items: []connectionCloseReceipt{}}, unknown("invalid_connection_targets", "Snapshot contains invalid or duplicate target IDs; no close was sent")
		}
		seen[id] = true
		out.Items[i] = connectionCloseReceipt{ID: id, Request: "not_sent", Effect: "absent"}
		if present[id] {
			indices = append(indices, i)
			out.Items[i].Effect = "unknown"
		}
	}
	out.ObservedTargets = len(indices)
	if len(indices) == 0 {
		remaining := 0
		out.RemainingTargets = &remaining
		return out, nil
	}
	jobs := make(chan int, len(indices))
	for _, i := range indices {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for n := 0; n < min(4, len(indices)); n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				item := &out.Items[i]
				if e := c.request(ctx, http.MethodDelete, []string{"connections", item.ID}, nil, nil, nil); e != nil {
					item.Request, item.Error = e.state, e
				} else {
					item.Request = "accepted"
				}
			}
		}()
	}
	wg.Wait()
	for _, i := range indices {
		if out.Items[i].Request != "not_sent" {
			out.RequestsSent++
		}
	}
	out.WriteSent = out.RequestsSent > 0
	_, after, e := getConnections(ctx, c)
	if e != nil {
		return out, unknown("connection_readback", "Selected connections could not be read back; inspect state before retrying")
	}
	present = make(map[string]bool, len(after.entries))
	for _, item := range after.entries {
		present[item.ID] = true
	}
	remaining := 0
	for i := range out.Items {
		if present[out.Items[i].ID] {
			out.Items[i].Effect = "active"
			remaining++
		} else {
			out.Items[i].Effect = "absent"
		}
	}
	out.RemainingTargets = &remaining
	if remaining > 0 {
		return out, unknown("connections_still_active", "Some selected connections remain active after the batch; inspect per-ID receipts")
	}
	return out, nil
}

func (a *application) connectionSelectionCommand(ctx context.Context, args []string) result {
	op := "connections " + args[0]
	var f connectionFilter
	var ids []string
	var e *commandError
	if args[0] == "close" && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		ids = args[1:]
		seen := map[string]bool{}
		for _, id := range ids {
			if !connectionID.MatchString(id) || strings.HasPrefix(id, "-") || seen[id] {
				return invalid(op, connectionsHelp)
			}
			seen[id] = true
		}
	} else {
		f, e = parseConnectionFilter(args[1:])
		if e != nil {
			return failed(op, "", e)
		}
		if !f.active() {
			return invalid(op, connectionsHelp)
		}
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	_, before, e := getConnections(ctx, c)
	if e != nil {
		return failed(op, p.ID, e)
	}
	if args[0] == "list" {
		raw, e := filteredConnectionSnapshot(before, f)
		if e != nil {
			return failed(op, p.ID, e)
		}
		var human strings.Builder
		fmt.Fprintf(&human, "%d of %d active connections match", len(connectionSnapshotIDs(before, f)), len(before.entries))
		for _, entry := range before.entries {
			if !f.matches(entry) {
				continue
			}
			destination := entry.Metadata.Host
			if destination == "" {
				destination = entry.Metadata.SniffHost
			}
			if destination == "" {
				destination = entry.Metadata.DestinationIP
			}
			fmt.Fprintf(&human, "\n%q  %q", redactRuntimeString(entry.ID, c.token), redactRuntimeString(destination, c.token))
		}
		r := verified(op, p.ID, safeRuntimeJSON(raw, c.token), human.String())
		r.Evidence = []readEvidence{{"GET", "/connections", "verified"}}
		return r
	}
	if f.active() {
		ids = connectionSnapshotIDs(before, f)
	}
	batch, e := closeObservedConnections(ctx, c, before, ids)
	scope := "ids"
	if f.active() {
		scope = "filter"
	}
	data := map[string]any{"scope": scope, "batch": batch}
	evidence := []readEvidence{{"GET", "/connections", "verified"}}
	if batch.WriteSent {
		evidence = append(evidence, readEvidence{"DELETE", "/connections/{id}", "attempted"})
	}
	if batch.ObservedTargets > 0 {
		readState := "verified"
		if batch.RemainingTargets == nil {
			readState = "unknown"
		}
		evidence = append(evidence, readEvidence{"GET", "/connections", readState})
	}
	if e != nil {
		r := failed(op, p.ID, e)
		r.Data, r.Evidence = data, evidence
		return r
	}
	human := fmt.Sprintf("%d selected active connections are absent in readback.", batch.ObservedTargets)
	if batch.ObservedTargets == 0 {
		human = "No matching active connections; no write sent."
	}
	r := verified(op, p.ID, data, human)
	r.Evidence = evidence
	return r
}
