package recorder

import (
	"bytes"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Data = map[string]any
type Event struct {
	ID       string `json:"id"`
	Backend  string `json:"backendId"`
	Kind     string `json:"kind"`
	At       string `json:"at"`
	Observed string `json:"observedAt"`
	Source   string `json:"source"`
	Data     Data   `json:"data"`
	Key      string `json:"-"`
}
type row struct {
	Event
	Key         string `json:"key,omitempty"`
	bytes       int
	frameOffset int64
	ordinal     int
}
type stream struct {
	State  string `json:"state"`
	At     string `json:"at,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type stateRef struct {
	Kind, Observed     string
	DataHash, MetaHash [32]byte
	Upload, Download   uint64
	CountersValid      bool
}
type rawCounter struct{ upload, download uint64 }

func dataHash(d Data) [32]byte { return sha256.Sum256(encoded(d)) }
func metadataHash(d Data) [32]byte {
	meta := Data{}
	for k, v := range d {
		if k != "upload" && k != "download" && k != "counterResetObserved" && k != "connectionReappeared" {
			meta[k] = v
		}
	}
	return dataHash(meta)
}

type history struct {
	sync.Mutex
	aggregating                   sync.Mutex
	segments                      []segmentMeta
	seq                           int64
	legacyActive                  bool
	reader                        *segmentReader
	readers                       int
	frameCacheSeq                 int64
	frameCacheValid               bool
	frameCache                    []journalFrame
	revisionFloors                map[string]revisionFloor
	snapshotBytes                 int64
	id, path                      string
	budget, size                  int64
	frames                        []journalFrame
	recent                        map[[12]byte]struct{}
	recentRing                    [8192][12]byte
	recentNext, recentCount       int
	readError                     error
	indexError                    error
	healthFloors                  map[string]string
	lateHealth                    int
	legacySHA                     [32]byte
	rowCount                      int
	last                          map[string]stateRef
	providerNames                 map[string]bool
	providerNameBytes             int
	providerCacheIncomplete       bool
	rawCounters                   map[string]rawCounter
	departed                      map[string]string
	streams                       map[string]stream
	pollAt, day                   string
	oldestDropped, summaryDropped string
	pendingSummary                string
	storageError                  bool
	secrets                       []string
}

func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:12]) }
func encoded(v any) []byte   { b, _ := json.Marshal(v); return b }
func openHistory(dir string, b Backend, max int64) (*history, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	if b.URL != "" { // A reused config ID must never expose another controller's old journal.
		marker := filepath.Join(dir, b.ID+".authority")
		f, err := os.OpenFile(marker, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
		if err == nil {
			_, we := f.WriteString(b.URL)
			ce := f.Close()
			if we != nil {
				return nil, we
			}
			if ce != nil {
				return nil, ce
			}
		} else if os.IsExist(err) {
			raw, re := os.ReadFile(marker)
			if re != nil {
				return nil, re
			}
			if string(raw) != b.URL {
				return nil, errors.New("journal authority changed: use a new stable ID or explicitly migrate the offline archive")
			}
		} else {
			return nil, err
		}
	}
	legacy := filepath.Join(dir, b.ID+".jsonl")
	h := &history{id: b.ID, path: filepath.Join(dir, b.ID+".journal"), budget: max, secrets: []string{b.Secret, b.Read, b.Receipt}}
	if e := finishLegacySegments(h.path, b.ID); e != nil {
		return nil, e
	}
	cleanupSegmentMigration(h.path, b.ID)
	var e error
	h.segments, e = listSegments(h.path, b.ID)
	if e != nil {
		return nil, e
	}
	if len(h.segments) > 0 {
		h.seq = h.segments[len(h.segments)-1].Seq + 1
	}
	if _, e := os.Stat(h.path); os.IsNotExist(e) {
		if len(h.segments) > 0 {
			f, se := os.Open(segmentPath(h.segmentDir(), h.segments[len(h.segments)-1].Seq))
			if se != nil {
				return nil, se
			}
			ident, se := journalIdentity(f)
			f.Close()
			if se != nil {
				return nil, se
			}
			if se = createJournal(h.path, ident); se != nil {
				return nil, se
			}
		} else if _, e = os.Stat(legacy); e == nil {
			if e = migrateJournal(h.path, legacy, b.ID, max); e != nil {
				return nil, e
			}
		} else if os.IsNotExist(e) {
			if e = createJournal(h.path, [32]byte{}); e != nil {
				return nil, e
			}
		} else {
			return nil, e
		}
	} else if e != nil {
		return nil, e
	}
	f, e := os.OpenFile(h.path, os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	h.legacySHA, e = journalIdentity(f)
	if e != nil {
		return nil, e
	}
	if e = validateLegacy(legacy, h.legacySHA); e != nil {
		return nil, e
	}
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	h.legacyActive = len(h.segments) == 0 && st.Size() > int64(journalHeaderSize)
	if st.Size()+h.archiveBytes()+supportBytes(h.path) > max {
		return nil, errors.New("journal exceeds budget; increase budget to reopen offline without losing history")
	}
	h.frames, h.size, e = scanFrames(f, b.ID, true, nil)
	if e != nil {
		return nil, e
	}
	if containsCompactFrame(h.frames) {
		// Interrupted replacement before the first segment was published
		// still originated from the nonlegacy writer.
		h.legacyActive = false
	}
	if e = h.index(); e != nil {
		return nil, e
	}
	if h.size < st.Size() {
		if e = preserveTornTail(h.path, h.size, st.Size()-h.size); e != nil {
			return nil, e
		}
		ts := now()
		v := h.event("coverage", ts, ts, "coverage:journal", Data{"stream": "journal", "state": "partial", "reason": "torn_frame_recovered", "discardedBytes": st.Size() - h.size})
		var payload bytes.Buffer
		if _, e = appendRawBatch(&payload, []row{v}); e != nil {
			return nil, e
		}
		// Close before rename on Windows. A crash before publication leaves
		// the original torn tail, so the next startup still detects the gap.
		f.Close()
		if h.totalBytes()+int64(payload.Len()) > h.budget {
			return nil, errors.New("increase budget to recover torn tail without losing history")
		}
		if e = h.repairTail(payload.Bytes()); e != nil {
			return nil, e
		}
	}
	if h.legacyActive && h.size > h.activeLimit() {
		f.Close()
		if e = h.migrateLegacySegments(); e != nil {
			return nil, e
		}
	}
	return h, nil
}

func (h *history) repairTail(payload []byte) error {
	if e := ensureScratch(filepath.Dir(h.path), h.size+int64(len(payload))); e != nil {
		return e
	}
	dst, e := os.CreateTemp(filepath.Dir(h.path), ".recorder-compact-"+h.id+"-*")
	if e != nil {
		return e
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	src, e := os.Open(h.path)
	if e != nil {
		return e
	}
	_, e = io.Copy(dst, io.NewSectionReader(src, 0, h.size))
	src.Close()
	if e != nil {
		return e
	}
	if _, e = dst.Write(payload); e != nil {
		return e
	}
	if e = dst.Sync(); e != nil {
		return e
	}
	frames, size, e := scanFrames(dst, h.id, false, nil)
	if e != nil {
		return e
	}
	if e = dst.Close(); e != nil {
		return e
	}
	published, e := publishJournal(dst.Name(), h.path)
	if !published {
		return e
	}
	h.frames, h.size = frames, size
	h.indexError = h.index()
	if e != nil {
		return e
	}
	return h.indexError
}
func eventHash(id string) ([12]byte, bool) {
	var val [12]byte
	if !validJournalKey(id) {
		return val, false
	}
	_, e := hex.Decode(val[:], []byte(id))
	return val, e == nil
}
func lookupHash(id string) [12]byte {
	if v, ok := eventHash(id); ok {
		return v
	}
	d := sha256.Sum256([]byte(id))
	var v [12]byte
	copy(v[:], d[:12])
	return v
}

type rowVersion struct {
	observed string
	offset   int64
	ordinal  int
}

func versionOf(v row) rowVersion { return rowVersion{v.Observed, v.frameOffset, v.ordinal} }
func newer(a, b rowVersion) bool {
	return a.observed > b.observed || (a.observed == b.observed && (a.offset > b.offset || (a.offset == b.offset && a.ordinal > b.ordinal)))
}
func (h *history) latest(id string) (row, bool, error) {
	f, close, e := h.openReader()
	if e != nil {
		return row{}, false, e
	}
	defer close()
	var best row
	exists := false
	hash := lookupHash(id)
	e = h.eachFrame(func(fm journalFrame) bool {
		return (!exists || fm.max >= best.Observed) && fm.maybe(hash)
	}, true, func(fm journalFrame) error {
		_, err := readFrame(f, fm.offset, fm.size, h.id, false, func(v row) error {
			if v.ID == id && v.Observed >= h.revisionFloors[id].Observed && (!exists || newer(versionOf(v), versionOf(best))) {
				best = v
				exists = true
			}
			return nil
		})
		return err
	})
	return best, exists, e
}
func (h *history) localLatest(f io.ReaderAt, fm journalFrame) (map[string]rowVersion, error) {
	return h.localLatestBounded(f, fm, nil)
}
func (h *history) localLatestBounded(f io.ReaderAt, fm journalFrame, scan *journalScanBudget) (map[string]rowVersion, error) {
	if !fm.duplicates {
		return nil, nil
	}
	latest := map[string]rowVersion{}
	_, e := scan.readFrame(f, fm, h.id, func(v row) error {
		if old, ok := latest[v.ID]; !ok || newer(versionOf(v), old) {
			latest[v.ID] = versionOf(v)
		}
		return nil
	})
	return latest, e
}
func (h *history) canonical(f io.ReaderAt, v row, local map[string]rowVersion) (bool, error) {
	return h.canonicalBounded(f, v, local, nil)
}

var errFrameFound = errors.New("frame search complete")

func (h *history) canonicalBounded(f io.ReaderAt, v row, local map[string]rowVersion, scan *journalScanBudget) (bool, error) {
	version := versionOf(v)
	if v.Observed < h.revisionFloors[v.ID].Observed {
		return false, nil
	}
	if old, ok := local[v.ID]; ok && newer(old, version) {
		return false, nil
	}
	// Rows generated after the legacy segment was sealed are immutable:
	// commit rejects duplicate event IDs; operation receipts are the only
	// intentionally revised identity. Legacy/custom IDs still use exact
	// global revision checks, including revisions outside the time window.
	seq := v.frameOffset / segmentStride
	legacy := h.legacyActive
	if seq != h.seq {
		legacy = true
		for _, m := range h.segments {
			if m.Seq == seq {
				legacy = m.Legacy
				break
			}
		}
	}
	generated := v.ID == digest(h.id+"|"+v.Kind+"|"+v.Key+"|"+v.At+"|"+string(encoded(v.Data)))
	if !legacy && v.Kind != "operation" && generated {
		return true, nil
	}
	hash := lookupHash(v.ID)
	e := h.eachFrame(func(fm journalFrame) bool {
		// Generated IDs include the original measurement time. A legacy
		// row with a custom ID may still revise any ID, so those frames
		// require the same exact global lookup regardless of its At range.
		return fm.max >= v.Observed && (!generated || fm.customIDs || fm.minAt == "" || (v.At >= fm.minAt && v.At <= fm.maxAt)) && fm.maybe(hash)
	}, false, func(fm journalFrame) error {
		if e := scan.check(); e != nil {
			return e
		}
		if fm.offset == v.frameOffset || (fm.max == v.Observed && fm.offset < v.frameOffset) {
			return nil
		}
		found := false
		_, e := scan.readFrame(f, fm, h.id, func(other row) error {
			if other.ID == v.ID && newer(versionOf(other), version) {
				found = true
			}
			return nil
		})
		if e != nil {
			return e
		}
		if found {
			return errFrameFound
		}
		return nil
	})
	if errors.Is(e, errFrameFound) {
		return false, nil
	}
	return e == nil, e
}
func (h *history) walkCanonical(frames []journalFrame, visit func(row) error, masks ...uint16) error {
	return h.walkCanonicalBounded(frames, visit, nil, masks...)
}
func (h *history) walkCanonicalBounded(frames []journalFrame, visit func(row) error, scan *journalScanBudget, masks ...uint16) error {
	f, close, e := h.openReader()
	if e != nil {
		return e
	}
	defer close()
	for _, fm := range frames {
		if e := scan.check(); e != nil {
			return e
		}
		local, e := h.localLatestBounded(f, fm, scan)
		if e != nil {
			return e
		}
		if _, e = scan.readFrame(f, fm, h.id, func(v row) error {
			if len(masks) > 0 && kindBit(v.Kind)&masks[0] == 0 {
				return nil
			}
			ok, e := h.canonicalBounded(f, v, local, scan)
			if e != nil {
				return e
			}
			if !ok {
				return nil
			}
			return visit(v)
		}, masks...); e != nil {
			return e
		}
	}
	return nil
}
func (h *history) cache(hash [12]byte) {
	if _, ok := h.recent[hash]; ok {
		return
	}
	if h.recentCount == len(h.recentRing) {
		delete(h.recent, h.recentRing[h.recentNext])
	} else {
		h.recentCount++
	}
	h.recentRing[h.recentNext] = hash
	h.recentNext = (h.recentNext + 1) % len(h.recentRing)
	h.recent[hash] = struct{}{}
}
func (h *history) has(v row) bool {
	if v.Kind == "operation" {
		prev, exists, e := h.latest(v.ID)
		if e != nil {
			h.readError = e
			return false
		}
		return exists && equalData(prev.Data, v.Data)
	}
	hash, ok := eventHash(v.ID)
	if !ok {
		return false
	}
	if _, exists := h.recent[hash]; exists {
		return true
	}
	var f *segmentReader
	var close func()
	defer func() {
		if close != nil {
			close()
		}
	}()
	e := h.eachFrame(func(fm journalFrame) bool {
		if fm.kinds&kindBit(v.Kind) == 0 {
			return false
		}
		if v.Kind == "health" {
			if v.At < fm.healthMinAt || v.At > fm.healthMaxAt {
				return false
			}
		} else if v.At == v.Observed && v.At > fm.max {
			return false
		}
		return fm.maybe(hash)
	}, true, func(fm journalFrame) error {
		if f == nil {
			var e error
			f, close, e = h.openReader()
			if e != nil {
				return e
			}
		}
		found := false
		_, e := readFrame(f, fm.offset, fm.size, h.id, false, func(other row) error {
			found = found || other.ID == v.ID
			return nil
		})
		if e != nil {
			return e
		}
		if found {
			return errFrameFound
		}
		return nil
	})
	if errors.Is(e, errFrameFound) {
		h.cache(hash)
		return true
	}
	if e != nil {
		h.readError = e
	}
	return false
}
func (h *history) walk(frames []journalFrame, visit func(row) error) error {
	f, e := os.Open(h.path)
	if e != nil {
		return e
	}
	defer f.Close()
	for _, fm := range frames {
		if _, e = readFrame(f, fm.offset, fm.size, h.id, false, visit); e != nil {
			return e
		}
	}
	return nil
}
func (h *history) index() error {
	h.last = map[string]stateRef{}
	h.providerNames = map[string]bool{}
	h.providerNameBytes = 0
	h.providerCacheIncomplete = false
	if h.rawCounters == nil {
		h.rawCounters = map[string]rawCounter{}
	}
	if h.departed == nil {
		h.departed = map[string]string{}
	}
	h.recent = map[[12]byte]struct{}{}
	h.recentNext, h.recentCount = 0, 0
	h.healthFloors = map[string]string{}
	h.streams = map[string]stream{}
	h.rowCount = 0
	h.oldestDropped, h.summaryDropped = "", ""
	latest := ""
	for _, f := range h.frames {
		if f.max > latest {
			latest = f.max
		}
	}
	for _, m := range h.segments {
		if m.Max > latest {
			latest = m.Max
		}
	}
	t, _ := time.Parse(time.RFC3339Nano, latest)
	connectionFloor := timestamp(t.Add(-5 * time.Minute))
	if !h.restoreCheckpoint() && len(h.segments) > 0 {
		reader, close, e := h.openReader()
		if e != nil {
			return e
		}
		defer close()
		for _, m := range h.segments {
			fs, e := h.groupFrames(frameGroup{meta: m})
			if e != nil {
				return e
			}
			for _, fm := range fs {
				if _, e = readFrame(reader, fm.offset, fm.size, h.id, false, func(v row) error { h.track(v, v.Observed >= connectionFloor); return nil }); e != nil {
					return e
				}
			}
		}
		h.saveCheckpoint()
	}
	if e := h.walk(h.frames, func(v row) error { h.track(v, v.Observed >= connectionFloor); return nil }); e != nil {
		return e
	}
	if e := h.loadRetention(); e != nil {
		return e
	}
	for k, v := range h.last {
		if v.Observed <= h.oldestDropped {
			delete(h.last, k)
		}
	}
	return nil
}
func (h *history) track(r row, keepConnection bool) {
	h.rowCount++
	if r.Kind != "operation" {
		if hash, ok := eventHash(r.ID); ok {
			h.cache(hash)
		}
	}
	if r.Key != "" && r.Kind != "health" && (r.Kind != "connection" || keepConnection) {
		old, exists := h.last[r.Key]
		if !exists || old.Observed <= r.Observed {
			limit := 32768
			if h.budget <= 8<<20 {
				limit = 8192
			}
			if exists || len(h.last) < limit || r.Kind == "coverage" || r.Kind == "controller" {
				ref := stateRef{Kind: r.Kind, Observed: r.Observed, DataHash: dataHash(r.Data)}
				if r.Kind == "connection" {
					ref.MetaHash = metadataHash(r.Data)
					var a, b bool
					ref.Upload, a = counter(r.Data["upload"])
					ref.Download, b = counter(r.Data["download"])
					ref.CountersValid = a && b
				}
				h.last[r.Key] = ref
				if r.Kind == "provider" {
					name, _ := r.Data["provider"].(string)
					if r.Data["present"] == false {
						if h.providerNames[name] {
							delete(h.providerNames, name)
							h.providerNameBytes -= len(name)
						}
					} else if !h.providerNames[name] {
						if len(h.providerNames) < 2048 && h.providerNameBytes+len(name) <= 256<<10 {
							h.providerNames[name] = true
							h.providerNameBytes += len(name)
						} else {
							h.providerCacheIncomplete = true
						}
					}
				}
			} else if r.Kind == "provider" {
				h.providerCacheIncomplete = true
			}
		}
	}
	if r.Kind == "coverage" {
		s, _ := r.Data["stream"].(string)
		state, _ := r.Data["state"].(string)
		reason, _ := r.Data["reason"].(string)
		switch s {
		case "version", "proxies", "providers", "connections", "journal", "health-retention":
			if old := h.streams[s]; old.At <= r.Observed {
				h.streams[s] = stream{state, r.Observed, reason}
			}
		}
	}
	if r.Kind == "summary" || r.Kind == "coverage" {
		if end, _ := r.Data["summaryDroppedThrough"].(string); end > h.summaryDropped {
			h.summaryDropped = end
		}
		if end, _ := r.Data["detailDroppedThrough"].(string); end > h.oldestDropped {
			h.oldestDropped = end
		}
	}
	if r.Kind == "summary" {
		var floors map[string]string
		_ = json.Unmarshal(encoded(r.Data["healthFloors"]), &floors)
		for k, v := range floors {
			if current, exists := h.healthFloors[k]; v > current && (exists || len(h.healthFloors) < 8192) {
				h.healthFloors[k] = v
			}
		}
		if end, _ := r.Data["detailDroppedThrough"].(string); end > h.oldestDropped {
			h.oldestDropped = end
		}
	}
}
func (h *history) event(kind, at, observed, key string, d Data) row {
	if at == "" {
		at = observed
	}
	source := "controller-sample"
	if kind == "coverage" || kind == "summary" {
		source = "recorder"
	}
	d = redact(d, h.secrets).(Data)
	if key != "" {
		key = "k:" + digest(key)
	}
	id := digest(h.id + "|" + kind + "|" + key + "|" + at + "|" + string(encoded(d)))
	return row{Event: Event{ID: id, Backend: h.id, Kind: kind, At: at, Observed: observed, Source: source, Data: d}, Key: key}
}
func (h *history) pruneConnections(ts string) {
	t, e := time.Parse(time.RFC3339Nano, ts)
	if e != nil {
		return
	}
	cut := timestamp(t.Add(-5 * time.Minute))
	stateCut := timestamp(t.Add(-24 * time.Hour))
	for key, v := range h.last {
		if (v.Kind == "connection" && v.Observed < cut) || ((v.Kind == "provider" || v.Kind == "group") && v.Observed < stateCut) {
			delete(h.last, key)
		}
	}
}
func (h *history) commit(out []row, ts string) error {
	// A previous pressure pass may have removed a segment but failed to
	// publish its in-memory summary/sparse evidence.
	if h.pendingSummary != "" {
		h.summaryDropped = max(h.summaryDropped, h.pendingSummary)
		if e := h.finishPressure(); e != nil {
			return e
		}
	}
	h.pruneConnections(ts)
	if h.indexError != nil {
		return h.indexError
	}
	if h.readError != nil {
		e := h.readError
		h.readError = nil
		return e
	}
	var batch []row
	var rawBytes int64
	dropped := map[string]int{}
	seen := map[string]bool{}
	for _, v := range out {
		if seen[v.ID] || h.has(v) {
			continue
		}
		rowBytes := len(encoded(v)) + 1
		if rowBytes > int(min(h.budget/3, int64(frameRawLimit))) {
			dropped[v.Kind]++
			if v.Kind == "provider" {
				name, _ := v.Data["provider"].(string)
				if len(name) < 1024 {
					batch = append(batch, h.event("provider", v.At, v.Observed, "provider:"+name, Data{"provider": name, "present": true, "membershipIncomplete": true}))
				}
			}
			continue
		}
		seen[v.ID] = true
		batch = append(batch, v)
		rawBytes += int64(rowBytes)
	}
	if len(dropped) > 0 {
		batch = append(batch, h.event("coverage", ts, ts, "coverage:journal", Data{"stream": "journal", "state": "partial", "reason": "record_size_limit", "omittedObservations": dropped}))
	}
	if h.readError != nil {
		e := h.readError
		h.readError = nil
		return e
	}
	if len(batch) == 0 && h.day == ts[:10] {
		return nil
	}
	var payload bytes.Buffer
	// Limit the transient encoded batch before compression as well as the
	// actual compressed tail. A single allowed frame can exceed the small
	// storage profiles' roll target, but never the existing row ceiling.
	rawLimit := max(int64(frameRawLimit), h.activeLimit())
	compressedLimit := min(h.budget/2, h.activeLimit()-int64(journalHeaderSize))
	if len(batch) <= 1 || rawBytes <= rawLimit {
		if _, e := appendRawBatch(&payload, batch); e != nil {
			return e
		}
	}
	if len(batch) > 1 && (rawBytes > rawLimit || int64(payload.Len()) > compressedLimit) {
		// Each sub-batch follows ordinary pressure accounting and durable
		// retention. Do not append a multi-megabyte poll to an empty tail.
		mid := len(batch) / 2
		if e := h.commit(batch[:mid], ts); e != nil {
			return e
		}
		return h.commit(batch[mid:], ts)
	}
	if h.shouldSeal(int64(payload.Len()), ts) || (h.size+int64(payload.Len()) > h.budget && len(h.frames) > 0) {
		if e := h.sealActive(); e != nil {
			return e
		}
	}
	preserved, e := h.expireSegments(ts, int64(payload.Len()))
	if e != nil {
		return e
	}
	if len(preserved) > 0 {
		batch = append(preserved, batch...)
		payload.Reset()
		if _, e = appendRawBatch(&payload, batch); e != nil {
			return e
		}
		if h.totalBytes()+int64(payload.Len()) > h.budget {
			return errors.New("retained evidence exceeds reserved budget")
		}
	}
	h.day = ts[:10]
	if payload.Len() == 0 {
		return h.finishPressure()
	}
	f, e := os.OpenFile(h.path, os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if st, e := f.Stat(); e != nil || st.Size() != h.size {
		return errors.New("journal changed outside active recorder")
	}
	written, e := f.WriteAt(payload.Bytes(), h.size)
	if e == nil && written != payload.Len() {
		e = errors.New("short journal write")
	}
	if e == nil {
		e = f.Sync()
	}
	if e != nil {
		_ = f.Truncate(h.size)
		return e
	}
	end := h.size + int64(payload.Len())
	var newFrames []journalFrame
	for off := h.size; off < end; {
		fm, e := readFrame(f, off, end-off, h.id, true, nil)
		if e != nil {
			_ = f.Truncate(h.size)
			return e
		}
		newFrames = append(newFrames, fm)
		off += fm.size
	}
	h.frames = append(h.frames, newFrames...)
	h.size = end
	for _, v := range batch {
		h.track(v, true)
	}
	return h.finishPressure()
}

func (h *history) state(out *[]row, kind, key, ts string, d Data) {
	if p, ok := h.last["k:"+digest(key)]; ok && p.DataHash == dataHash(redact(d, h.secrets).(Data)) {
		return
	}
	*out = append(*out, h.event(kind, ts, ts, key, d))
}
func (h *history) setStream(out *[]row, name, state, reason, ts string) {
	d := Data{"stream": name, "state": state}
	if reason != "" {
		d["reason"] = reason
	}
	key := "coverage:" + name
	prev, exists := h.last["k:"+digest(key)]
	previous, _ := time.Parse(time.RFC3339Nano, prev.Observed)
	current, _ := time.Parse(time.RFC3339Nano, ts)
	if !exists || current.Sub(previous) >= 5*time.Minute {
		*out = append(*out, h.event("coverage", ts, ts, key, d))
	} else {
		h.state(out, "coverage", key, ts, d)
	}
	h.streams[name] = stream{state, ts, reason}
}

// A later phase of the same poll can discover an incomplete tracking
// scope. Replace the provisional ok row so equal timestamps do not present
// contradictory coverage states.
func (h *history) replaceStream(out *[]row, name, state, reason, ts string) {
	kept := (*out)[:0]
	for _, v := range *out {
		if v.Kind != "coverage" || v.Data["stream"] != name {
			kept = append(kept, v)
		}
	}
	*out = kept
	h.setStream(out, name, state, reason, ts)
}

type eventHeap struct {
	events    []Event
	ascending bool
}

func (h eventHeap) Len() int { return len(h.events) }
func (h eventHeap) Less(i, j int) bool {
	if h.ascending {
		return older(h.events[j], h.events[i])
	}
	return older(h.events[i], h.events[j])
}
func (h eventHeap) Swap(i, j int) { h.events[i], h.events[j] = h.events[j], h.events[i] }
func (h *eventHeap) Push(v any)   { h.events = append(h.events, v.(Event)) }
func (h *eventHeap) Pop() any {
	xs := h.events
	v := xs[len(xs)-1]
	h.events = xs[:len(xs)-1]
	return v
}
func older(a, b Event) bool {
	return a.Observed < b.Observed || (a.Observed == b.Observed && a.ID < b.ID)
}

var errInvalidCursor = errors.New("invalid cursor")

func (h *history) page(from, to, kind, cursor string, limit int, filters map[string]string) (Data, error) {
	return h.pageContext(context.Background(), from, to, kind, cursor, limit, filters)
}
func (h *history) pageContext(ctx context.Context, from, to, kind, cursor string, limit int, filters map[string]string) (Data, error) {
	view, release, e := h.snapshot(ctx)
	if e != nil {
		return nil, e
	}
	defer release()
	return view.pageSnapshot(ctx, from, to, kind, cursor, limit, filters)
}
func (h *history) pageSnapshot(ctx context.Context, from, to, kind, cursor string, limit int, filters map[string]string) (Data, error) {
	mask := uint16(0)
	if kind != "" {
		mask = kindBit(kind)
	}
	scan := &journalScanBudget{ctx: ctx, bytes: math.MaxInt64, frames: math.MaxInt}
	events, next, e := h.pageFile(h.reader, from, to, kind, cursor, limit, filters, false, mask, scan)
	if e != nil {
		return nil, e
	}
	st := map[string]stream{}
	for k, v := range h.streams {
		st[k] = v
	}
	coverage := Data{"lastPollAt": h.pollAt, "streams": st, "detailDroppedThrough": h.oldestDropped, "summaryDroppedThrough": h.summaryDropped, "storageError": h.storageError, "connectionsSampled": st["connections"].State == "ok", "retention": h.retentionStatus()}
	return Data{"version": 1, "events": events, "nextCursor": next, "coverage": coverage}, nil
}

// Directional bounded merge of immutable frames. Canonical revisions are
// checked against the whole journal before applying a cursor or a filter,
// so an older revision cannot reappear on a later page after compaction.
func (h *history) pageFile(f io.ReaderAt, from, to, kind, cursor string, limit int, filters map[string]string, ascending bool, mask uint16, scan *journalScanBudget) ([]Event, string, error) {
	var boundary Event
	if cursor != "" {
		parts := strings.Split(cursor, "~")
		if len(parts) != 2 || parts[1] == "" {
			return nil, "", errInvalidCursor
		}
		ts, e := date(parts[0])
		if e != nil || ts != parts[0] {
			return nil, "", errInvalidCursor
		}
		boundary = Event{Observed: parts[0], ID: parts[1]}
	}
	list := eventHeap{events: make([]Event, 0, limit), ascending: ascending}
	sizes := map[string]int{}
	pageBytes := 0
	pageBudget := int(min(h.budget/8, 2<<20))
	more := false
	groups := h.frameGroups()
	sort.SliceStable(groups, func(i, j int) bool {
		if ascending {
			return groups[i].meta.Min < groups[j].meta.Min
		}
		return groups[i].meta.Max > groups[j].meta.Max
	})
	eligible := func(fm journalFrame) bool {
		return !((from != "" && fm.max < from) || (to != "" && fm.min > to) || (mask != 0 && fm.kinds&mask == 0) ||
			(cursor != "" && ((ascending && fm.max < boundary.Observed) || (!ascending && fm.min > boundary.Observed))))
	}
	beyond := func(fm journalFrame) bool {
		return more && list.Len() > 0 && ((ascending && fm.min > list.events[0].Observed) || (!ascending && fm.max < list.events[0].Observed))
	}
	for _, g := range groups {
		if e := scan.check(); e != nil {
			return nil, "", e
		}
		if !eligible(g.meta.frame()) {
			continue
		}
		if beyond(g.meta.frame()) {
			break
		}
		frames, e := h.groupFrames(g)
		if e != nil {
			return nil, "", e
		}
		sort.SliceStable(frames, func(i, j int) bool {
			if ascending {
				return frames[i].min < frames[j].min
			}
			return frames[i].max > frames[j].max
		})
		for _, fm := range frames {
			if e := scan.check(); e != nil {
				return nil, "", e
			}
			if !eligible(fm) {
				continue
			}
			if beyond(fm) {
				break
			}
			local, e := h.localLatestBounded(f, fm, scan)
			if e != nil {
				return nil, "", e
			}
			_, e = scan.readFrame(f, fm, h.id, func(v row) error {
				if (cursor != "" && ((ascending && !older(boundary, v.Event)) || (!ascending && !older(v.Event, boundary)))) || (from != "" && v.Observed < from) || (to != "" && v.Observed > to) || (kind != "" && v.Kind != kind) || (mask != 0 && kindBit(v.Kind)&mask == 0) || !matchEvent(v, filters) {
					return nil
				}
				if list.Len() >= limit && ((ascending && !older(v.Event, list.events[0])) || (!ascending && !older(list.events[0], v.Event))) {
					// A matching older candidate might be a stale revision.
					// Canonical check still needed to decide whether a next page exists.
					ok, e := h.canonicalBounded(f, v, local, scan)
					if e != nil {
						return e
					}
					if ok {
						more = true
					}
					return nil
				}
				ok, e := h.canonicalBounded(f, v, local, scan)
				if e != nil {
					return e
				}
				if !ok {
					return nil
				}
				heap.Push(&list, v.Event)
				sizes[v.ID] = v.bytes
				pageBytes += v.bytes
				for list.Len() > limit || (pageBytes > pageBudget && list.Len() > 1) {
					old := heap.Pop(&list).(Event)
					pageBytes -= sizes[old.ID]
					delete(sizes, old.ID)
					more = true
				}
				return nil
			}, mask)
			if e != nil {
				return nil, "", e
			}
		}
	}
	sort.Slice(list.events, func(i, j int) bool {
		if ascending {
			return older(list.events[i], list.events[j])
		}
		return older(list.events[j], list.events[i])
	})
	next := ""
	if more && list.Len() > 0 {
		r := list.events[list.Len()-1]
		next = r.Observed + "~" + r.ID
	}
	return list.events, next, nil
}
