package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
)

const batchConcurrency = 3
const maxBatchItems = 1000

// A batch has one selected Controller and a bounded, explicit set of resources.
// The target is resolved before workers start; no job may switch profiles.
type batchTarget struct {
	Name     string   `json:"name"`
	Provider string   `json:"provider,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	Kind     string   `json:"kind"`
	problem  *commandError
	resource proxyResource
}

type batchItem struct {
	batchTarget
	Started   bool          `json:"started"`
	Operation string        `json:"operation,omitempty"`
	State     string        `json:"state"`
	Data      any           `json:"data,omitempty"`
	Evidence  any           `json:"evidence,omitempty"`
	Error     *commandError `json:"error,omitempty"`
}

type excludedBatchTarget struct {
	batchTarget
	Reason string `json:"reason"`
}

// Explicit names precede command flags. --all is its own selection and cannot
// be mixed with names. Duplicate explicit names are rejected before requests.
func batchSelection(args []string) (names []string, all bool, flags []string, e *commandError) {
	if len(args) > 0 && args[0] == "--all" {
		if len(args) > 1 && !strings.HasPrefix(args[1], "--") {
			return nil, false, nil, usage("Do not combine --all with explicit names")
		}
		return nil, true, args[1:], nil
	}
	seen := map[string]bool{}
	for i, name := range args {
		if strings.HasPrefix(name, "--") {
			flags = args[i:]
			break
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\x00\r\n") || seen[name] {
			return nil, false, nil, usage("Use unique, valid explicit resource names")
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 || len(names) > maxBatchItems {
		return nil, false, nil, usage("Choose explicit names (up to 1000), or --all")
	}
	return names, false, flags, nil
}

func finishBatch(ctx context.Context, op, id, selection string, targets []batchTarget, excluded []excludedBatchTarget, execute func(context.Context, batchTarget) result) result {
	if len(targets)+len(excluded) > maxBatchItems {
		return invalid(op, "Batch exceeds 1000 resources; choose a smaller explicit set")
	}
	items := make([]batchItem, len(targets))
	workers := min(batchConcurrency, len(targets))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				t := targets[i]
				item := batchItem{batchTarget: t}
				var r result
				switch {
				case t.problem != nil:
					r = failed(op, id, t.problem)
				case ctx.Err() != nil:
					r = failed(op, id, unknown("cancelled", "Batch cancelled before this item started"))
				default:
					item.Started = true
					r = execute(ctx, t)
				}
				item.Operation, item.State, item.Data, item.Evidence, item.Error = r.Operation, r.State, r.Data, r.Evidence, r.Error
				items[i] = item
			}
		}()
	}
	for i := range targets {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if excluded == nil {
		excluded = []excludedBatchTarget{}
	}
	counts := map[string]int{"verified": 0, "accepted": 0, "failed": 0, "unknown": 0, "unsupported": 0}
	unknownOutcome := false
	for _, item := range items {
		counts[item.State]++
		unknownOutcome = unknownOutcome || item.State == "unknown" || (item.Error != nil && item.Error.exit == 4)
	}
	data := map[string]any{"selection": selection, "concurrency": workers, "items": items, "counts": counts, "excluded": excluded}
	human := fmt.Sprintf("%d items: %d verified, %d accepted, %d failed, %d unknown, %d unsupported; %d excluded", len(items), counts["verified"], counts["accepted"], counts["failed"], counts["unknown"], counts["unsupported"], len(excluded))
	if counts["verified"]+counts["accepted"] == len(items) {
		r := verified(op, id, data, human)
		if counts["accepted"] > 0 {
			r.State = "accepted"
		}
		return r
	}
	state, code, exit := "partial", "batch_partial", 1
	switch {
	case unknownOutcome:
		code, exit = "batch_unknown", 4
		if counts["unknown"] == len(items) {
			state = "unknown"
		}
	case counts["unsupported"] == len(items):
		state, code, exit = "unsupported", "batch_unsupported", 3
	case counts["failed"] == len(items):
		state, code = "failed", "batch_failed"
	}
	r := failed(op, id, &commandError{Code: code, Message: human + "; inspect item results before retrying", state: state, exit: exit})
	r.Data = data
	return r
}

func visibleProxyProvider(name string, p providerResource) bool {
	return name != "default" && p.VehicleType != "Compatible"
}

func (a *application) providerUpdateBatch(ctx context.Context, op, kind string, args []string) result {
	names, all, flags, e := batchSelection(args)
	if e != nil || len(flags) != 0 {
		return invalid(op, providersHelp)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	selection := "explicit"
	excluded := []excludedBatchTarget{}
	if all {
		selection = "all"
		inventory, e := providerInventory(ctx, c, kind)
		if e != nil {
			return failed(op, p.ID, e)
		}
		for name, entry := range inventory {
			if name == "" || entry.Name != name {
				return failed(op, p.ID, unknown("invalid_response", "Controller returned an invalid provider inventory entry"))
			}
			if kind == "proxies" && !visibleProxyProvider(name, entry) {
				excluded = append(excluded, excludedBatchTarget{batchTarget{Name: name, Kind: "provider"}, "virtual or default provider"})
				continue
			}
			names = append(names, name)
		}
		slices.Sort(names)
		slices.SortFunc(excluded, func(a, b excludedBatchTarget) int { return strings.Compare(a.Name, b.Name) })
	}
	targets := make([]batchTarget, 0, len(names))
	for _, name := range names {
		targets = append(targets, batchTarget{Name: name, Kind: "provider"})
	}
	return finishBatch(ctx, op, p.ID, selection, targets, excluded, func(ctx context.Context, target batchTarget) result {
		return updateProvider(ctx, c, op, p.ID, kind, target.Name)
	})
}
