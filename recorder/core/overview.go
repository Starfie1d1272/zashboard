package recorder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"sort"
	"time"
)

const overviewBucket = 5 * time.Minute
const overviewBins = 24 * 60 / 5
const overviewSlab = 6

var overviewStreams = [...]string{"version", "proxies", "providers", "connections"}

type overviewPoint struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Passed     int    `json:"passed"`
	Total      int    `json:"total"`
	Incomplete bool   `json:"incomplete,omitempty"`
}
type overviewProbe struct {
	at, observed int64
	id           [32]byte
	delay        uint64
	passed       bool
}

func (h *history) overview(ctx context.Context, end time.Time, interval int) (Data, error) {
	return h.overviewWithBudget(ctx, end, interval, 4096, 32<<20)
}
func (h *history) overviewWithBudget(ctx context.Context, end time.Time, interval, frameLimit int, byteLimit int64) (Data, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	view, release, e := h.snapshot(ctx)
	if e != nil {
		return nil, e
	}
	defer release()
	scan := &journalScanBudget{ctx: ctx, bytes: byteLimit, frames: frameLimit}
	return view.overviewSnapshot(end, interval, frameLimit, scan)
}

func (h *history) overviewSnapshot(end time.Time, interval, frameLimit int, scan *journalScanBudget) (Data, error) {
	queryLimited := false
	var scanErr error
	classifyErr := func(e error) {
		if errors.Is(e, errJournalScanLimit) || errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled) {
			queryLimited = true
		} else if e != nil {
			scanErr = e
		}
	}
	asOf := timestamp(end)
	start := end.Add(-24 * time.Hour)
	from := timestamp(start)
	// A health result can refer to an earlier probe time, so original
	// health timestamps and coverage observation timestamps have separate
	// window predicates. Collect only lightweight descriptors for this
	// query's 24 hours, not full retained indexes or Bloom filters.
	var catalog []journalFrame
	catalogReady := h.eachFrame(func(f journalFrame) bool {
		return (f.kinds&kindBit("coverage") != 0 && f.max >= from && f.min <= asOf) ||
			(f.kinds&kindBit("health") != 0 && f.healthMaxAt >= from && f.healthMinAt <= asOf && f.min <= asOf)
	}, true, func(f journalFrame) error {
		if e := scan.check(); e != nil {
			return e
		}
		if len(catalog) >= frameLimit {
			return errJournalScanLimit
		}
		f.bloom = nil // canonical lookup still reads the complete derived index
		catalog = append(catalog, f)
		return nil
	}) == nil
	if !catalogReady {
		// Very dense or damaged histories keep the existing bounded,
		// recent-first scan path and its normal error/coverage semantics.
		catalog = nil
	}
	candidates := func(match func(journalFrame) bool) ([]journalFrame, error) {
		var result []journalFrame
		if catalogReady {
			for _, f := range catalog {
				if e := scan.check(); e != nil {
					return nil, e
				}
				if match(f) {
					result = append(result, f)
				}
			}
			return result, nil
		}
		e := h.eachFrame(match, true, func(f journalFrame) error {
			if e := scan.check(); e != nil {
				return e
			}
			if len(result) >= frameLimit {
				return errJournalScanLimit
			}
			result = append(result, f)
			return nil
		})
		if e != nil {
			return nil, e
		}
		return result, nil
	}
	points := make([]overviewPoint, overviewBins)
	for i := range points {
		points[i] = overviewPoint{From: timestamp(start.Add(time.Duration(i) * overviewBucket)), To: timestamp(start.Add(time.Duration(i+1) * overviewBucket))}
		if h.oldestDropped != "" && points[i].From <= h.oldestDropped {
			points[i].Incomplete = true
		}
	}
	// Durable loss markers matter independently of successful controller
	// polls. A dropped health row may have an original timestamp anywhere
	// before its observation, so the affected prefix is conservatively partial.
	firstOK, lastBad, lastOK := map[string]string{}, map[string]string{}, map[string]string{}
	lossThrough := ""
	coverageIncomplete := false
	coverageFrames, e := candidates(func(f journalFrame) bool {
		return f.kinds&kindBit("coverage") != 0 && f.max >= points[0].From && f.min <= asOf
	})
	if e == nil {
		e = h.walkCanonicalBounded(coverageFrames, func(r row) error {
			if r.Kind != "coverage" || r.Observed < points[0].From || r.Observed > asOf {
				return nil
			}
			name, _ := r.Data["stream"].(string)
			state, _ := r.Data["state"].(string)
			reason, _ := r.Data["reason"].(string)
			if name == "journal" && state != "ok" {
				relevant := reason != "rollup_budget_limit"
				if reason == "record_size_limit" {
					if omitted, ok := r.Data["omittedObservations"].(map[string]any); ok {
						n, valid := counter(omitted["health"])
						relevant = valid && n > 0
					}
				}
				if relevant && r.Observed > lossThrough {
					lossThrough = r.Observed
				}
			}
			if name == "health-retention" && state == "partial" && r.Observed > lossThrough {
				lossThrough = r.Observed
			}
			required := false
			for _, k := range overviewStreams {
				if name == k {
					required = true
					break
				}
			}
			if !required {
				return nil
			}
			if state == "ok" {
				if firstOK[name] == "" || r.Observed < firstOK[name] {
					firstOK[name] = r.Observed
				}
				if r.Observed > lastOK[name] {
					lastOK[name] = r.Observed
				}
			} else if state != "disabled" && r.Observed > lastBad[name] {
				lastBad[name] = r.Observed
			}
			return nil
		}, scan, kindBit("coverage"))
	}
	if e != nil {
		classifyErr(e)
		coverageIncomplete = true
	}
	for i := range points {
		if coverageIncomplete || (lossThrough != "" && points[i].From <= lossThrough) {
			points[i].Incomplete = true
		}
	}
	if h.streams["health-retention"].State == "partial" {
		points[len(points)-1].Incomplete = true
	}
	// At most thirty minutes of unique latest observations are resident.
	// The fixed-size identity avoids retaining arbitrary provider/node/target labels.
	// An extreme cardinality limit is explicit, not an inferred failure.
	limit := 32768
	if h.budget <= 8<<20 {
		limit = 8192
	}
	var median *float64
	for s := overviewBins - overviewSlab; s >= 0; s -= overviewSlab {
		lo, hi := points[s].From, points[s+overviewSlab-1].To
		frames, err := candidates(func(fm journalFrame) bool {
			return fm.kinds&kindBit("health") != 0 && fm.min <= asOf && fm.healthMaxAt >= lo && fm.healthMinAt <= hi
		})
		if err != nil {
			classifyErr(err)
			for i := 0; i < s+overviewSlab; i++ {
				points[i].Incomplete = true
			}
			break
		}
		type keyedProbe struct {
			key [32]byte
			bin int
		}
		latest := make(map[keyedProbe]overviewProbe)
		err = h.walkCanonicalBounded(frames, func(r row) error {
			if r.Kind != "health" || r.Observed > asOf || r.At < lo || r.At > hi || (r.At == hi && s+overviewSlab != overviewBins) {
				return nil
			}
			when, err := time.Parse(time.RFC3339Nano, r.At)
			if err != nil {
				return nil
			}
			observed, err := time.Parse(time.RFC3339Nano, r.Observed)
			if err != nil {
				return nil
			}
			bin := int(when.Sub(start) / overviewBucket)
			if bin == overviewBins && r.At == asOf {
				bin--
			}
			if bin < s || bin >= s+overviewSlab {
				return nil
			}
			node, _ := r.Data["node"].(string)
			provider, _ := r.Data["provider"].(string)
			target, _ := r.Data["target"].(string)
			pass, valid := r.Data["success"].(bool)
			delay, validDelay := counter(r.Data["delayMs"])
			if node == "" || !valid || (pass && (!validDelay || delay == 0)) {
				points[bin].Incomplete = true
				return nil
			}
			key := keyedProbe{sha256.Sum256(encoded([]string{provider, node, target})), bin}
			prev, exists := latest[key]
			if !exists && len(latest) >= limit {
				points[bin].Incomplete = true
				return nil
			}
			identity := sha256.Sum256([]byte(r.ID))
			if exists {
				if prev.at > when.UnixNano() || (prev.at == when.UnixNano() && prev.observed > observed.UnixNano()) {
					return nil
				}
				if prev.at == when.UnixNano() && prev.observed == observed.UnixNano() {
					if prev.passed != pass || prev.delay != delay {
						points[bin].Incomplete = true
					}
					// Stable tie break independent of physical compaction order;
					// conflicting measurements are explicitly incomplete.
					if bytes.Compare(prev.id[:], identity[:]) >= 0 {
						return nil
					}
				}
			}
			latest[key] = overviewProbe{when.UnixNano(), observed.UnixNano(), identity, delay, pass}
			if r.Data["retentionUncertain"] == true {
				points[bin].Incomplete = true
			}
			return nil
		}, scan, kindBit("health"))
		if err != nil {
			classifyErr(err)
			for i := 0; i < s+overviewSlab; i++ {
				points[i].Incomplete = true
			}
		}
		var delays []uint64
		for key, sample := range latest {
			points[key.bin].Total++
			if sample.passed {
				points[key.bin].Passed++
				if key.bin == overviewBins-1 {
					delays = append(delays, sample.delay)
				}
			}
		}
		if len(delays) > 0 {
			sort.Slice(delays, func(i, j int) bool { return delays[i] < delays[j] })
			m := float64(delays[len(delays)/2])
			if len(delays)%2 == 0 {
				m = (m + float64(delays[len(delays)/2-1])) / 2
			}
			median = &m
		}
		if err != nil {
			break
		}
	}
	// Recorder coverage is independent of probe outcomes. A stale last poll
	// cannot affirm current controller state, and a disabled stream stays distinct.
	streams := map[string]stream{}
	storageError := h.storageError || h.indexError != nil || scanErr != nil
	poll, _ := time.Parse(time.RFC3339Nano, h.pollAt)
	fresh := !poll.IsZero() && end.Sub(poll) <= time.Duration(interval*2+15)*time.Second && !poll.After(end)
	recording := "recording"
	if storageError {
		recording = "storage_error"
	} else if !fresh {
		recording = "gap"
	}
	allReady := true
	for _, name := range overviewStreams {
		st := h.streams[name]
		if st.State == "" || (!fresh && st.State != "disabled") {
			st.State = "unknown"
		}
		if st.State != "ok" && st.State != "disabled" {
			allReady = false
		}
		streams[name] = st
	}
	if recording == "recording" && !allReady {
		recording = "partial"
	}
	// Recent durable interruption followed by current good coverage qualifies
	// as recovered, but the first startup alone does not.
	if recording == "recording" {
		recent := timestamp(end.Add(-15 * time.Minute))
		for _, name := range overviewStreams {
			if firstOK[name] != "" && firstOK[name] < lastBad[name] && lastBad[name] >= recent && lastOK[name] > lastBad[name] {
				recording = "recovered"
				break
			}
		}
	}
	if (recording == "recording" || recording == "recovered") && points[len(points)-1].Incomplete {
		recording = "partial"
	}
	if scanErr != nil || h.indexError != nil {
		for i := range points {
			points[i].Incomplete = true
		}
	} else if storageError {
		points[len(points)-1].Incomplete = true
	}
	return Data{"version": 1, "backendId": h.id, "asOf": asOf, "bucketSeconds": int(overviewBucket / time.Second), "scope": "latest-provider-node-target-per-window", "trend": points, "current": points[len(points)-1], "medianMs": median, "coverage": Data{"lastPollAt": h.pollAt, "streams": streams, "intervalSeconds": interval, "storageError": storageError, "recording": recording, "queryLimited": queryLimited, "retention": h.retentionStatus()}}, nil
}
