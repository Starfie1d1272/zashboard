package main

import (
	"context"
	"slices"
	"strings"
)

func latencyTestable(node proxyResource) bool {
	return !node.group() && !oneOf(strings.ToLower(node.Type), "reject", "rejectdrop", "block")
}

func nodeIdentity(provider, name string) string { return provider + "\x00" + name }

type nodeCatalog struct {
	items      map[string]batchTarget
	byName     map[string][]batchTarget
	groups     map[string]bool
	incomplete []string
}

func loadNodeCatalog(ctx context.Context, c *controllerClient) (nodeCatalog, *commandError) {
	out := nodeCatalog{items: map[string]batchTarget{}, byName: map[string][]batchTarget{}, groups: map[string]bool{}}
	direct, e := readProxyInventory(ctx, c)
	if e != nil {
		return out, e
	}
	providers, e := providerInventory(ctx, c, "proxies")
	if e != nil {
		return out, e
	}
	add := func(node proxyResource, provider string) *commandError {
		if node.Name == "" || node.Type == "" {
			return unknown("invalid_response", "Controller returned an invalid provider member")
		}
		if node.group() {
			out.groups[node.Name] = true
			return nil
		}
		key := nodeIdentity(provider, node.Name)
		if _, exists := out.items[key]; exists {
			return unknown("duplicate_member", "Controller returned duplicate scoped member identities")
		}
		item := batchTarget{Name: node.Name, Provider: provider, Kind: "node", resource: node}
		out.items[key] = item
		out.byName[node.Name] = append(out.byName[node.Name], item)
		return nil
	}
	for name, provider := range providers {
		if name == "" || provider.Name != name {
			return out, unknown("invalid_response", "Controller returned an invalid provider inventory entry")
		}
		if !visibleProxyProvider(name, provider) {
			continue
		}
		if provider.Proxies == nil {
			out.incomplete = append(out.incomplete, name)
			continue
		}
		for _, node := range provider.Proxies {
			if e := add(node, name); e != nil {
				return out, e
			}
		}
	}
	slices.Sort(out.incomplete)
	for name, node := range direct {
		if node.group() {
			out.groups[name] = true
			continue
		}
		// A matching provider-owner hint is positive identity evidence. Do not
		// measure the same scoped member again via the top-level inventory.
		if node.Provider != "" {
			if prior, found := out.items[nodeIdentity(node.Provider, name)]; found {
				if prior.resource.Type != node.Type {
					return out, unknown("inventory_mismatch", "Controller inventories disagree on a scoped node identity")
				}
				continue
			}
		}
		if e := add(node, ""); e != nil {
			return out, e
		}
	}
	return out, nil
}

func (catalog nodeCatalog) named(name string) batchTarget {
	item := batchTarget{Name: name, Kind: "node"}
	matches := catalog.byName[name]
	// If every known identity of a name is an untestable leaf, the manual
	// group scope may exclude it even when multiple providers expose it.
	if len(matches) > 1 && len(catalog.incomplete) == 0 && !catalog.groups[name] {
		allUntestable := true
		for _, match := range matches {
			allUntestable = allUntestable && !latencyTestable(match.resource)
		}
		if allUntestable {
			item.resource = matches[0].resource
			return item
		}
	}
	if len(matches) > 1 || (len(matches) > 0 && catalog.groups[name]) {
		item.problem = unknown("ambiguous_node", "Multiple scoped resources have this name; use test node or explicit test provider-members")
		return item
	}
	if len(matches) == 1 && len(catalog.incomplete) == 0 {
		return matches[0]
	}
	if catalog.groups[name] && len(matches) == 0 {
		item.Kind, item.problem = "group", unsupported("A policy group is not an eligible leaf; use test group or test group-members")
		return item
	}
	if len(catalog.incomplete) > 0 {
		item.problem = unknown("inventory_incomplete", "Some provider member inventories are unavailable; use an explicit provider scope")
		return item
	}
	item.problem = failure("node_not_found", "Named node was not found in the Controller inventory")
	return item
}

func sortedNodeTargets(items map[string]batchTarget) []batchTarget {
	out := make([]batchTarget, 0, len(items))
	for _, target := range items {
		out = append(out, target)
	}
	slices.SortFunc(out, func(a, b batchTarget) int {
		return strings.Compare(nodeIdentity(a.Provider, a.Name), nodeIdentity(b.Provider, b.Name))
	})
	return out
}

func prepareGroups(inventory map[string]proxyResource, names []string, all bool) ([]batchTarget, []excludedBatchTarget) {
	var excluded []excludedBatchTarget
	if all {
		for name, g := range inventory {
			if name == "GLOBAL" || (g.All != nil && len(*g.All) == 0) {
				reason := "empty group"
				if name == "GLOBAL" {
					reason = "GLOBAL is outside the all-groups scope"
				}
				excluded = append(excluded, excludedBatchTarget{batchTarget{Name: name, Kind: "group"}, reason})
				continue
			}
			names = append(names, name)
		}
		slices.Sort(names)
		slices.SortFunc(excluded, func(a, b excludedBatchTarget) int { return strings.Compare(a.Name, b.Name) })
	}
	targets := make([]batchTarget, 0, len(names))
	for _, name := range names {
		t := batchTarget{Name: name, Kind: "group"}
		if g, ok := inventory[name]; ok {
			t.resource = g
			if all && g.All == nil {
				t.problem = unknown("members_unknown", "Controller did not report this group's members")
			}
		} else {
			t.problem = failure("group_not_found", "Policy group was not found in the Controller inventory")
		}
		targets = append(targets, t)
	}
	return targets, excluded
}

func prepareGroupMembers(groups []batchTarget, catalog nodeCatalog) ([]batchTarget, []excludedBatchTarget) {
	selected := map[string]batchTarget{}
	excluded := map[string]excludedBatchTarget{}
	var other []batchTarget
	merge := func(key string, member batchTarget, group string) {
		if prev, found := selected[key]; found {
			if !slices.Contains(prev.Groups, group) {
				prev.Groups = append(prev.Groups, group)
			}
			selected[key] = prev
			return
		}
		member.Groups = []string{group}
		selected[key] = member
	}
	for _, group := range groups {
		if group.problem != nil {
			other = append(other, group)
			continue
		}
		if group.resource.All == nil {
			group.problem = unknown("members_unknown", "Controller did not report this group's members")
			other = append(other, group)
			continue
		}
		for _, name := range *group.resource.All {
			member := catalog.named(name)
			key := nodeIdentity(member.Provider, name)
			if member.problem == nil && !latencyTestable(member.resource) {
				prev, ok := excluded[key]
				if !ok {
					prev = excludedBatchTarget{member, "not latency-testable"}
				}
				if !slices.Contains(prev.Groups, group.Name) {
					prev.Groups = append(prev.Groups, group.Name)
				}
				excluded[key] = prev
				continue
			}
			if member.Kind == "group" && member.problem != nil && member.problem.Code == "unsupported" {
				prev, ok := excluded[key]
				if !ok {
					member.problem = nil
					prev = excludedBatchTarget{member, "nested policy group; not an explicit leaf"}
				}
				if !slices.Contains(prev.Groups, group.Name) {
					prev.Groups = append(prev.Groups, group.Name)
				}
				excluded[key] = prev
				continue
			}
			merge(key, member, group.Name)
		}
	}
	targets := append(other, sortedNodeTargets(selected)...)
	out := make([]excludedBatchTarget, 0, len(excluded))
	for _, item := range excluded {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b excludedBatchTarget) int {
		return strings.Compare(nodeIdentity(a.Provider, a.Name), nodeIdentity(b.Provider, b.Name))
	})
	return targets, out
}

func (a *application) probeBatch(ctx context.Context, scope string, args []string) result {
	op := "test " + scope
	provider := ""
	if scope == "provider-members" {
		if len(args) < 2 || args[0] == "" || strings.HasPrefix(args[0], "--") {
			return invalid(op, testHelp)
		}
		provider, args = args[0], args[1:]
	}
	names, all, flags, e := batchSelection(args)
	if e != nil {
		return failed(op, "", e)
	}
	o, e := a.parseProbeOptions(op, flags)
	if e != nil {
		return failed(op, "", e)
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	selection := "explicit"
	if all {
		selection = "all"
	}
	var targets []batchTarget
	var excluded []excludedBatchTarget
	switch scope {
	case "groups", "group-members":
		inventory, e := readGroupInventory(ctx, c)
		if e != nil {
			return failed(op, p.ID, e)
		}
		groups, groupExcluded := prepareGroups(inventory, names, all)
		if len(groups)+len(groupExcluded) > maxBatchItems {
			return invalid(op, "Batch exceeds 1000 groups; choose a smaller explicit set")
		}
		if scope == "groups" {
			return finishBatch(ctx, op, p.ID, selection, groups, groupExcluded, func(ctx context.Context, t batchTarget) result {
				return runGroupProbe(ctx, c, "test group", p.ID, t.Name, o.params(), o.data())
			})
		}
		// No leaf inventory is needed for an empty/unknown selected group set.
		var catalog nodeCatalog
		for _, group := range groups {
			if group.problem == nil && group.resource.All != nil && len(*group.resource.All) > 0 {
				catalog, e = loadNodeCatalog(ctx, c)
				if e != nil {
					return failed(op, p.ID, e)
				}
				break
			}
		}
		targets, excluded = prepareGroupMembers(groups, catalog)
		excluded = append(groupExcluded, excluded...)
	case "nodes":
		catalog, e := loadNodeCatalog(ctx, c)
		if e != nil {
			return failed(op, p.ID, e)
		}
		if all {
			for _, target := range sortedNodeTargets(catalog.items) {
				if !latencyTestable(target.resource) {
					excluded = append(excluded, excludedBatchTarget{target, "not latency-testable"})
					continue
				}
				targets = append(targets, target)
			}
			for _, name := range catalog.incomplete {
				targets = append(targets, batchTarget{Name: name, Kind: "provider", problem: unknown("members_unknown", "Controller did not supply this provider's member inventory")})
			}
		} else {
			for _, name := range names {
				targets = append(targets, catalog.named(name))
			}
		}
	case "provider-members":
		item, e := readProvider(ctx, c, "proxies", provider)
		if e != nil {
			return failed(op, p.ID, e)
		}
		if item.Proxies == nil {
			return failed(op, p.ID, unknown("members_unknown", "Controller did not supply this provider's member inventory"))
		}
		members := make(map[string]proxyResource, len(item.Proxies))
		for _, node := range item.Proxies {
			if node.Name == "" || node.Type == "" || members[node.Name].Name != "" {
				return failed(op, p.ID, unknown("invalid_response", "Controller returned invalid or duplicate provider members"))
			}
			members[node.Name] = node
		}
		if all {
			for name := range members {
				names = append(names, name)
			}
			slices.Sort(names)
		}
		for _, name := range names {
			t := batchTarget{Name: name, Provider: provider, Kind: "node"}
			if node, found := members[name]; found {
				t.resource = node
				if all && !latencyTestable(node) {
					excluded = append(excluded, excludedBatchTarget{t, "not latency-testable or a policy group"})
					continue
				}
			} else {
				t.problem = failure("node_not_found", "Named member was not in this provider's inventory")
			}
			targets = append(targets, t)
		}
	}
	for i := range targets {
		t := &targets[i]
		if t.problem == nil && !latencyTestable(t.resource) {
			t.problem = unsupported("This resource is not an eligible leaf node")
		}
	}
	return finishBatch(ctx, op, p.ID, selection, targets, excluded, func(ctx context.Context, t batchTarget) result {
		childOp := "test node"
		if t.Provider != "" {
			childOp = "test provider"
		}
		return runNodeProbe(ctx, c, childOp, p.ID, t.Provider, t.Name, o, true)
	})
}
