package main

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"time"
)

// Exact match against *observed* connection chain, never Smart.now.
func matchEvent(v row, filters map[string]string) bool {
	var chain, providers []string
	if v.Kind == "connection" {
		jsonUnmarshalStrings(v.Data["chains"], &chain)
		jsonUnmarshalStrings(v.Data["providerChains"], &providers)
	}
	contains := func(a []string, w string) bool {
		for _, x := range a {
			if x == w {
				return true
			}
		}
		return false
	}
	for k, w := range filters {
		if w == "" {
			continue
		}
		var ok bool
		switch {
		case k == "source":
			ok = v.Source == w
		case v.Kind == "connection" && k == "chain":
			ok = contains(chain, w)
		case v.Kind == "connection" && k == "group":
			ok = len(chain) > 1 && contains(chain[1:], w)
		case v.Kind == "connection" && k == "node":
			ok = len(chain) > 0 && chain[0] == w
		case v.Kind == "connection" && k == "provider":
			ok = len(providers) > 0 && providers[0] == w
		case v.Kind == "connection" && k == "providerChain":
			ok = contains(providers, w)
		default:
			s, _ := v.Data[k].(string)
			ok = s == w
		}
		if !ok {
			return false
		}
	}
	return true
}
func counter(v any) (uint64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, e := strconv.ParseUint(string(x), 10, 64)
		return n, e == nil
	case uint64:
		return x, true
	case int:
		if x >= 0 {
			return uint64(x), true
		}
	}
	return 0, false
}

type routeBucket struct {
	Node          string `json:"node,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Group         string `json:"group,omitempty"`
	Overflow      bool   `json:"overflow,omitempty"`
	Samples       int    `json:"samples"`
	RouteEpisodes int    `json:"routeEpisodes"`
	Intervals     int    `json:"sameRouteIntervals"`
	DeltaUpload   uint64 `json:"observedDeltaUploadBytes"`
	DeltaDownload uint64 `json:"observedDeltaDownloadBytes"`
	FirstUpload   uint64 `json:"firstObservedUploadBytes"`
	FirstDownload uint64 `json:"firstObservedDownloadBytes"`
	FirstInWindow int    `json:"connectionsStartedWithinWindow"`
	Excluded      int    `json:"unattributedIntervalsOrBaselines"`
}
type connectionPoint struct {
	at, start, route string
	upload, download uint64
}

func (h *history) aggregate(from, to string, filters map[string]string) Data {
	h.Lock()
	defer h.Unlock()
	start, _ := time.Parse(time.RFC3339Nano, from)
	lookback := timestamp(start.Add(-6 * time.Minute))
	var frames []journalFrame
	for _, f := range h.frames {
		if f.kinds&kindBit("connection") != 0 && f.max >= lookback && f.min <= to {
			frames = append(frames, f)
		}
	}
	// Connection blocks preserve commit order. Guard against wall-clock
	// reversals and reused IDs rather than assigning an invented delta.
	state := map[string]connectionPoint{}
	buckets := map[[3]string]*routeBucket{}
	overflow := &routeBucket{Overflow: true}
	samples, omitted, badCounters, changedRoute, outOfOrder, reset := 0, 0, 0, 0, 0, 0
	saturated := false
	add := func(dst *uint64, n uint64) {
		if *dst > math.MaxUint64-n {
			*dst = math.MaxUint64
			saturated = true
		} else {
			*dst += n
		}
	}
	err := h.walk(frames, func(v row) error {
		if v.Kind != "connection" || v.Observed < lookback || v.Observed > to {
			return nil
		}
		id, _ := v.Data["connectionId"].(string)
		st, _ := v.Data["start"].(string)
		up, uok := counter(v.Data["upload"])
		down, dok := counter(v.Data["download"])
		match := v.Observed >= from && matchEvent(v, filters)
		if id == "" || !uok || !dok {
			if match {
				badCounters++
			}
			return nil
		}
		var chain, providers []string
		jsonUnmarshalStrings(v.Data["chains"], &chain)
		jsonUnmarshalStrings(v.Data["providerChains"], &providers)
		var k [3]string
		if len(chain) > 0 {
			k[0] = chain[0]
			k[2] = chain[len(chain)-1]
		}
		if len(providers) > 0 {
			k[1] = providers[0]
		}
		route := string(encoded([][]string{chain, providers}))
		prev, exists := state[id]
		stateLimit := 32768
		if h.budget <= 8<<20 {
			stateLimit = 8192
		}
		if !exists && len(state) >= stateLimit {
			if match {
				omitted++
			}
			return nil
		}
		if exists && prev.at >= v.Observed {
			if match {
				outOfOrder++
			}
			return nil
		}
		state[id] = connectionPoint{v.Observed, st, route, up, down}
		if !match {
			return nil
		}
		samples++
		bucket := buckets[k]
		if bucket == nil {
			if len(buckets) >= 256 {
				bucket = overflow
			} else {
				bucket = &routeBucket{Node: k[0], Provider: k[1], Group: k[2]}
				buckets[k] = bucket
			}
		}
		bucket.Samples++
		if !exists || prev.route != route || prev.start != st || prev.at < from {
			bucket.RouteEpisodes++
		}
		switch {
		case exists && prev.start == st && prev.route == route && prev.at >= from && up >= prev.upload && down >= prev.download:
			bucket.Intervals++
			add(&bucket.DeltaUpload, up-prev.upload)
			add(&bucket.DeltaDownload, down-prev.download)
		case !exists:
			parsed, e := date(st)
			if e == nil && parsed >= from && parsed <= v.Observed {
				bucket.FirstInWindow++
				add(&bucket.FirstUpload, up)
				add(&bucket.FirstDownload, down)
			} else {
				bucket.Excluded++
			}
		default:
			bucket.Excluded++
			if prev.route != route {
				changedRoute++
			}
			if prev.start != st || up < prev.upload || down < prev.download {
				reset++
			}
		}
		return nil
	})
	results := make([]*routeBucket, 0, len(buckets)+1)
	for _, v := range buckets {
		results = append(results, v)
	}
	sort.Slice(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Node < b.Node
	})
	if overflow.Samples > 0 {
		results = append(results, overflow)
	}
	return Data{"version": 1, "from": from, "to": to, "filters": filters, "samples": samples, "routes": results, "omittedByQueryLimit": omitted, "invalidCounters": badCounters, "changedRouteIntervalsExcluded": changedRoute, "counterResetIntervalsExcluded": reset, "outOfOrderSamplesExcluded": outOfOrder, "counterOverflow": saturated, "storageError": h.storageError || err != nil, "detailDroppedThrough": h.oldestDropped, "summaryDroppedThrough": h.summaryDropped, "interpretation": "Observed counter changes between same-chain samples only. First samples within the window are separate; boundary, route-change, reset and missing intervals are not assigned to a route. Short connections and final counters can be unobserved; these are not total traffic or billing."}
}
