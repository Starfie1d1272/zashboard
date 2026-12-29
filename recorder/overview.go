package main

import (
	"bytes"
	"crypto/sha256"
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

func (h *history) overview(end time.Time, interval int) Data {
	h.Lock()
	defer h.Unlock()
	asOf := timestamp(end)
	start := end.Add(-24 * time.Hour)
	points := make([]overviewPoint, overviewBins)
	for i := range points {
		points[i] = overviewPoint{From: timestamp(start.Add(time.Duration(i) * overviewBucket)), To: timestamp(start.Add(time.Duration(i+1) * overviewBucket))}
		if h.oldestDropped != "" && points[i].From <= h.oldestDropped {
			points[i].Incomplete = true
		}
	}
	// At most thirty minutes of unique latest observations are resident.
	// The fixed-size identity avoids retaining arbitrary provider/node/target labels.
	// An extreme cardinality limit is explicit, not an inferred failure.
	limit := 32768
	if h.budget <= 8<<20 {
		limit = 8192
	}
	var median *float64
	var scanErr error
	for s := 0; s < overviewBins; s += overviewSlab {
		lo, hi := points[s].From, points[s+overviewSlab-1].To
		var candidates []journalFrame
		for _, fm := range h.frames {
			if fm.kinds&kindBit("health") != 0 && fm.min <= asOf && fm.healthMaxAt >= lo && fm.healthMinAt <= hi {
				candidates = append(candidates, fm)
			}
		}
		type keyedProbe struct {
			key [32]byte
			bin int
		}
		latest := make(map[keyedProbe]overviewProbe)
		err := h.walkCanonical(candidates, func(r row) error {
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
		}, kindBit("health"))
		if err != nil {
			scanErr = err
			break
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
	// Recent durable interruption followed by current good coverage qualifies as
	// recovered, but the first ever startup does not.
	if recording == "recording" {
		recent := timestamp(end.Add(-15 * time.Minute))
		var candidates []journalFrame
		for _, fm := range h.frames {
			if fm.kinds&kindBit("coverage") != 0 && fm.max >= points[0].From && fm.min <= asOf {
				candidates = append(candidates, fm)
			}
		}
		firstOK, lastBad, lastOK := map[string]string{}, map[string]string{}, map[string]string{}
		e := h.walkCanonical(candidates, func(r row) error {
			if r.Observed < points[0].From || r.Observed > asOf {
				return nil
			}
			name, _ := r.Data["stream"].(string)
			if _, ok := streams[name]; !ok {
				return nil
			}
			state, _ := r.Data["state"].(string)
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
		}, kindBit("coverage"))
		if e != nil {
			storageError = true
			recording = "storage_error"
		} else {
			for _, name := range overviewStreams {
				if firstOK[name] != "" && firstOK[name] < lastBad[name] && lastBad[name] >= recent && lastOK[name] > lastBad[name] {
					recording = "recovered"
					break
				}
			}
		}
	}
	if scanErr != nil || h.indexError != nil {
		for i := range points {
			points[i].Incomplete = true
		}
	} else if storageError {
		points[len(points)-1].Incomplete = true
	}
	return Data{"version": 1, "backendId": h.id, "asOf": asOf, "bucketSeconds": int(overviewBucket / time.Second), "scope": "latest-provider-node-target-per-window", "trend": points, "current": points[len(points)-1], "medianMs": median, "coverage": Data{"lastPollAt": h.pollAt, "streams": streams, "intervalSeconds": interval, "storageError": storageError, "recording": recording}}
}
