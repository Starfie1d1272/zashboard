package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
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
	at, start, route                      string
	upload, download                      uint64
	matched, ambiguous, reset, reappeared bool
	epoch                                 uint64
	bucket                                [3]string
}

func (h *history) aggregate(from, to string, filters map[string]string, intervalSeconds ...int) Data {
	result, err := h.aggregateContext(context.Background(), from, to, filters, intervalSeconds...)
	if err != nil {
		return Data{"storageError": true}
	}
	return result
}

func (h *history) aggregateContext(ctx context.Context, from, to string, filters map[string]string, intervalSeconds ...int) (Data, error) {
	// One query per backend keeps old journal generations and readers bounded.
	if !h.aggregating.TryLock() {
		return nil, errors.New("aggregate already running")
	}
	defer h.aggregating.Unlock()
	snapshot, raw, err := h.connectionSnapshot(ctx, aggregateLookback(from, intervalSeconds...))
	if err != nil {
		return nil, err
	}
	return snapshot.aggregateSnapshot(ctx, bytes.NewReader(raw), from, to, filters, intervalSeconds...)
}

func (h *history) connectionSnapshot(ctx context.Context, lookback string) (*history, []byte, error) {
	h.Lock()
	defer h.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if h.indexError != nil {
		return nil, nil, h.indexError
	}
	// Copy compressed journal bytes before releasing the lock. Windows
	// cannot replace an open destination with MoveFileEx, even with
	// delete sharing. The snapshot never creates another archive on disk.
	f, err := os.Open(h.path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	// Retain all frames that could contain a canonical revision, including
	// revisions observed after the requested upper bound.
	snapshot := &history{id: h.id, budget: h.budget, oldestDropped: h.oldestDropped, summaryDropped: h.summaryDropped, storageError: h.storageError}
	var size int64
	for _, frame := range h.frames {
		if frame.max >= lookback {
			snapshot.frames = append(snapshot.frames, frame)
			size += frame.size
		}
	}
	raw := make([]byte, size)
	var offset int64
	for i := range snapshot.frames {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		frame := &snapshot.frames[i]
		if _, err = f.ReadAt(raw[offset:offset+frame.size], frame.offset); err != nil {
			return nil, nil, err
		}
		frame.offset = offset
		offset += frame.size
	}
	return snapshot, raw, nil
}

func aggregateGrace(intervalSeconds ...int) time.Duration {
	interval := 30
	if len(intervalSeconds) > 0 && intervalSeconds[0] > 0 {
		interval = intervalSeconds[0]
	}
	return 5*time.Minute + 2*time.Duration(interval)*time.Second
}

func aggregateLookback(from string, intervalSeconds ...int) string {
	start, _ := time.Parse(time.RFC3339Nano, from)
	return timestamp(start.Add(-aggregateGrace(intervalSeconds...)))
}

func (h *history) aggregateSnapshot(ctx context.Context, f io.ReaderAt, from, to string, filters map[string]string, intervalSeconds ...int) (Data, error) {
	scan := &journalScanBudget{ctx: ctx, bytes: math.MaxInt64, frames: math.MaxInt}
	grace := aggregateGrace(intervalSeconds...)
	lookback := aggregateLookback(from, intervalSeconds...)
	state := map[string]connectionPoint{}
	pending := map[string]connectionPoint{}
	limit := 32768
	if h.budget <= 8<<20 {
		limit = 8192
	}
	buckets := map[[3]string]*routeBucket{}
	overflow := &routeBucket{Overflow: true}
	samples, omitted, badCounters, changedRoute, outOfOrder, reset, filterBoundary, gap := 0, 0, 0, 0, 0, 0, 0, 0
	saturated := false
	add := func(dst *uint64, n uint64) {
		if *dst > math.MaxUint64-n {
			*dst = math.MaxUint64
			saturated = true
		} else {
			*dst += n
		}
	}
	coverageOK := false
	coverageStart := ""
	var epoch uint64
	pendingAt := ""
	pendingCoverageBad, pendingCoverageOK, pendingJournalGap := false, false, false
	flush := func() {
		if pendingCoverageBad {
			epoch++
			coverageOK = false
			coverageStart = ""
		} else if pendingCoverageOK {
			if !coverageOK {
				coverageStart = pendingAt
			}
			coverageOK = true
		}
		if pendingJournalGap {
			epoch++
			if coverageOK {
				coverageStart = pendingAt
			}
		}
		pendingCoverageBad, pendingCoverageOK, pendingJournalGap = false, false, false

		// An expired point cannot support another continuous interval. Drop
		// it from the working set instead of retaining all historical IDs.
		t, _ := time.Parse(time.RFC3339Nano, pendingAt)
		cut := timestamp(t.Add(-grace))
		for id, point := range state {
			if point.at < cut {
				delete(state, id)
			}
		}
		ids := make([]string, 0, len(pending))
		for id := range pending {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			point := pending[id]
			prev, exists := state[id]
			if !exists && len(state) >= limit {
				if point.matched {
					omitted++
				}
				continue
			}
			point.epoch = epoch
			stored := point
			stored.bucket = [3]string{}
			state[id] = stored
			if !point.matched {
				continue
			}
			if point.ambiguous {
				outOfOrder++
				continue
			}
			samples++
			k := point.bucket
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
			if !exists || prev.route != point.route || prev.start != point.start || prev.at < from || !prev.matched {
				bucket.RouteEpisodes++
			}
			if exists && prev.ambiguous {
				outOfOrder++
				bucket.Excluded++
				continue
			}
			if !exists {
				parsed, e := date(point.start)
				if e == nil && parsed < cut {
					gap++
				}
				if e == nil && parsed >= cut && parsed >= from && parsed <= point.at && coverageOK && coverageStart != "" && parsed >= coverageStart && !point.reset && !point.reappeared && (h.oldestDropped == "" || parsed > h.oldestDropped) {
					bucket.FirstInWindow++
					add(&bucket.FirstUpload, point.upload)
					add(&bucket.FirstDownload, point.download)
				} else {
					bucket.Excluded++
				}
				continue
			}
			t0, _ := time.Parse(time.RFC3339Nano, prev.at)
			t1, _ := time.Parse(time.RFC3339Nano, point.at)
			routeChanged := prev.route != point.route
			resetObserved := point.reset || point.start == "" || prev.start == "" || prev.start != point.start || point.upload < prev.upload || point.download < prev.download
			boundary := !prev.matched || prev.at < from
			gapObserved := !coverageOK || point.reappeared || prev.epoch != point.epoch || t1.Sub(t0) > grace || t1.Sub(t0) <= 0 || (h.oldestDropped != "" && prev.at <= h.oldestDropped)
			if routeChanged || resetObserved || boundary || gapObserved {
				bucket.Excluded++
				if routeChanged {
					changedRoute++
				}
				if resetObserved {
					reset++
				}
				if boundary {
					filterBoundary++
				}
				if gapObserved {
					gap++
				}
				continue
			}
			bucket.Intervals++
			add(&bucket.DeltaUpload, point.upload-prev.upload)
			add(&bucket.DeltaDownload, point.download-prev.download)
		}
		clear(pending)
	}
	// Bounded chronological page merge, not physical frame order. Priority
	// evidence copied later during compaction may be much older than retained
	// frames. Process all coverage markers at a timestamp before attributing
	// any connection intervals at that timestamp.
	cursor := ""
	var walkErr error
	for {
		events, next, e := h.pageFile(f, lookback, to, "", cursor, 512, nil, true, kindBit("connection")|kindBit("coverage"), scan)
		if e != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			walkErr = e
			break
		}
		for _, event := range events {
			v := row{Event: event}
			if pendingAt != "" && pendingAt != v.Observed {
				flush()
			}
			pendingAt = v.Observed
			if v.Kind == "coverage" {
				stream, _ := v.Data["stream"].(string)
				status, _ := v.Data["state"].(string)
				if stream == "connections" {
					if status == "ok" {
						pendingCoverageOK = true
					} else {
						pendingCoverageBad = true
					}
				}
				if stream == "journal" && status != "ok" {
					pendingJournalGap = true
				}
				continue
			}
			id, _ := v.Data["connectionId"].(string)
			st, _ := v.Data["start"].(string)
			up, uok := counter(v.Data["upload"])
			down, dok := counter(v.Data["download"])
			matched := v.Observed >= from && matchEvent(v, filters)
			if id == "" || !uok || !dok {
				if matched {
					badCounters++
				}
				continue
			}
			// Hash arbitrary identifiers/route descriptions instead of keeping
			// large historical labels in per-connection state.
			key := digest(id)
			if previous, ok := pending[key]; ok {
				previous.ambiguous = true
				previous.matched = previous.matched || matched
				pending[key] = previous
				if matched {
					outOfOrder++
				}
				continue
			}
			if len(pending) >= limit {
				if matched {
					omitted++
				}
				continue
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
			// Bound labels kept in the transient query result. A pathological
			// label is explicitly omitted from attribution rather than truncated.
			if len(k[0])+len(k[1])+len(k[2]) > 1024 {
				if matched {
					omitted++
				}
				continue
			}
			route := digest(string(encoded([]any{chain, providers, v.Data["rule"], v.Data["rulePayload"]})))
			// Start must be a valid timestamp to identify a connection instance.
			if _, e := date(st); e != nil {
				st = ""
			}
			pending[key] = connectionPoint{at: v.Observed, start: st, route: route, upload: up, download: down, matched: matched, reset: v.Data["counterResetObserved"] == true, reappeared: v.Data["connectionReappeared"] == true, bucket: k}
		}
		if next == "" {
			flush()
			break
		}
		cursor = next
	}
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
	return Data{"version": 1, "from": from, "to": to, "filters": filters, "samples": samples, "routes": results, "omittedByQueryLimit": omitted, "invalidCounters": badCounters, "changedRouteIntervalsExcluded": changedRoute, "counterResetIntervalsExcluded": reset, "filterOrWindowBoundariesExcluded": filterBoundary, "coverageOrGapIntervalsExcluded": gap, "outOfOrderSamplesExcluded": outOfOrder, "counterOverflow": saturated, "storageError": h.storageError || walkErr != nil, "detailDroppedThrough": h.oldestDropped, "summaryDroppedThrough": h.summaryDropped, "interpretation": "Observed counter changes between same-route and same-rule samples matching both filter endpoints, with continuous coverage and bounded observation gaps. First samples within the window are separate; boundary, route-change, reset, reappearance and missing intervals are not assigned to a route. Short connections and final counters can be unobserved; these are not total traffic or billing."}, nil
}
