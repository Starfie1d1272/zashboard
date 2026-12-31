package recorder

import (
	"bytes"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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
	if _, e := os.Stat(h.path); os.IsNotExist(e) {
		if _, e = os.Stat(legacy); e == nil {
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
	if st.Size() > max {
		return nil, errors.New("journal exceeds budget; increase budget to reopen offline without losing history")
	}
	h.frames, h.size, e = scanFrames(f, b.ID, true, nil)
	if e != nil {
		return nil, e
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
		if h.size+int64(payload.Len()) <= h.budget {
			if e = h.repairTail(payload.Bytes()); e != nil {
				return nil, e
			}
		} else if e = h.compact([]row{v}, payload.Bytes(), ts); e != nil {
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
	f, e := os.Open(h.path)
	if e != nil {
		return row{}, false, e
	}
	defer f.Close()
	var best row
	exists := false
	hash := lookupHash(id)
	for i := len(h.frames) - 1; i >= 0; i-- {
		fm := h.frames[i]
		if exists && fm.max < best.Observed {
			continue
		}
		if !fm.maybe(hash) {
			continue
		}
		if _, e = readFrame(f, fm.offset, fm.size, h.id, false, func(v row) error {
			if v.ID == id && (!exists || newer(versionOf(v), versionOf(best))) {
				best = v
				exists = true
			}
			return nil
		}); e != nil {
			return row{}, false, e
		}
	}
	return best, exists, nil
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
func (h *history) canonicalBounded(f io.ReaderAt, v row, local map[string]rowVersion, scan *journalScanBudget) (bool, error) {
	version := versionOf(v)
	if old, ok := local[v.ID]; ok && newer(old, version) {
		return false, nil
	}
	hash := lookupHash(v.ID)
	for i, fm := range h.frames {
		if scan != nil && i%64 == 0 {
			if e := scan.check(); e != nil {
				return false, e
			}
		}
		if fm.offset == v.frameOffset || fm.max < v.Observed || (fm.max == v.Observed && fm.offset < v.frameOffset) || !fm.maybe(hash) {
			continue
		}
		found := false
		if _, e := scan.readFrame(f, fm, h.id, func(other row) error {
			if other.ID == v.ID && newer(versionOf(other), version) {
				found = true
			}
			return nil
		}); e != nil {
			return false, e
		}
		if found {
			return false, nil
		}
	}
	return true, nil
}
func (h *history) walkCanonical(frames []journalFrame, visit func(row) error, masks ...uint16) error {
	return h.walkCanonicalBounded(frames, visit, nil, masks...)
}
func (h *history) walkCanonicalBounded(frames []journalFrame, visit func(row) error, scan *journalScanBudget, masks ...uint16) error {
	f, e := os.Open(h.path)
	if e != nil {
		return e
	}
	defer f.Close()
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
		}); e != nil {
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
	// Every candidate frame is checked exactly on disk. The bounded recent
	// cache absorbs recurring controller history; per-frame Bloom filters
	// avoid scanning frames for new IDs without risking false duplicates.
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	for i := len(h.frames) - 1; i >= 0; i-- {
		fm := h.frames[i]
		if fm.kinds&kindBit(v.Kind) == 0 {
			continue
		}
		// A health ID is bound to the original measurement time; other
		// ordinary event IDs are bound to the observer time. This rejects
		// an unrelated frame before touching its Bloom filter.
		if v.Kind == "health" {
			if v.At < fm.healthMinAt || v.At > fm.healthMaxAt {
				continue
			}
		} else if v.At == v.Observed && v.At > fm.max {
			continue
		}
		if !fm.maybe(hash) {
			continue
		}
		if f == nil {
			var e error
			f, e = os.Open(h.path)
			if e != nil {
				h.readError = e
				return false
			}
		}
		found := false
		_, e := readFrame(f, fm.offset, fm.size, h.id, false, func(existing row) error {
			if existing.ID == v.ID {
				found = true
			}
			return nil
		})
		if e != nil {
			h.readError = e
			return false
		}
		if found {
			h.cache(hash)
			return true
		}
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
	t, _ := time.Parse(time.RFC3339Nano, latest)
	connectionFloor := timestamp(t.Add(-5 * time.Minute))
	return h.walk(h.frames, func(v row) error { h.track(v, v.Observed >= connectionFloor); return nil })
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
	dropped := map[string]int{}
	seen := map[string]bool{}
	for _, v := range out {
		if seen[v.ID] || h.has(v) {
			continue
		}
		if len(encoded(v))+1 > min(int(h.budget/3), frameRawLimit) {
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
	if _, e := appendRawBatch(&payload, batch); e != nil {
		return e
	}
	if int64(payload.Len()) > h.budget/2 && len(batch) > 1 {
		// A large initial controller history must not permanently block
		// later polls. Commit bounded sub-batches, each subject to ordinary
		// pressure accounting and durable retention markers.
		mid := len(batch) / 2
		if e := h.commit(batch[:mid], ts); e != nil {
			return e
		}
		return h.commit(batch[mid:], ts)
	}
	t, _ := time.Parse(time.RFC3339Nano, ts)
	detail := timestamp(t.Add(-7 * 24 * time.Hour))
	expired := false
	if h.day != ts[:10] {
		summaryCut := timestamp(t.Add(-90 * 24 * time.Hour))
		for _, f := range h.frames {
			if (f.kinds != kindBit("summary") && f.max < detail) || (f.kinds == kindBit("summary") && f.max < summaryCut) {
				expired = true
				break
			}
		}
	}
	if h.size+int64(payload.Len()) > h.budget || expired {
		return h.compact(batch, payload.Bytes(), ts)
	}
	h.day = ts[:10]
	if payload.Len() == 0 {
		return nil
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
	return nil
}

func (h *history) compact(batch []row, payload []byte, ts string) error {
	t, _ := time.Parse(time.RFC3339Nano, ts)
	detail := timestamp(t.Add(-7 * 24 * time.Hour))
	summaryCut := timestamp(t.Add(-90 * 24 * time.Hour))
	// Reclaim whole immutable blocks once under pressure, leaving headroom.
	// Keep the latest detail and retain sparse actions/failures from evicted
	// recent blocks within a separate bounded reserve.
	var ordered = append([]journalFrame{}, h.frames...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].max > ordered[j].max })
	used := int64(journalHeaderSize + len(payload))
	if used > h.budget {
		return errors.New("batch alone exceeds physical journal budget")
	}
	keep := map[int64]bool{}
	var evict []journalFrame
	for _, f := range ordered {
		if f.max >= detail && f.kinds != kindBit("summary") && used+f.size <= h.budget*3/4 {
			keep[f.offset] = true
			used += f.size
		} else {
			evict = append(evict, f)
		}
	}
	type agg struct {
		dayRollup
		count   int
		through string
		counts  map[string]int
		floors  map[string]string
	}
	sums := map[string]*agg{}
	var priority [][]byte
	var priorityBytes int64
	priorityLimit := min(h.budget/8, int64(1<<20))
	pinned := map[string]bool{}
	// Sparse receipts, selections, provider membership and coverage
	// incidents cannot be displaced by a flood of health failures.
	routePinned := map[string]bool{}
	for pass := 0; pass < 3; pass++ {
		limit := priorityLimit
		if pass == 1 {
			limit = priorityBytes + (priorityLimit-priorityBytes)*2/3
		}
		if e := h.walkCanonical(evict, func(v row) error {
			if v.Observed < detail || pinned[v.ID] {
				return nil
			}
			var route string
			switch pass {
			case 0:
				if !important(v) || v.Kind == "health" {
					return nil
				}
			case 1:
				if v.Kind != "health" || !important(v) {
					return nil
				}
			case 2:
				if v.Kind != "connection" {
					return nil
				}
				route = digest(string(encoded([]any{v.Data["chains"], v.Data["providerChains"], v.Data["rule"]})))
				if routePinned[route] {
					return nil
				}
			}
			line := encoded(v)
			n := int64(len(line) + 1)
			if priorityBytes+n <= limit {
				priority = append(priority, line)
				priorityBytes += n
				pinned[v.ID] = true
				if route != "" {
					routePinned[route] = true
				}
			}
			return nil
		}); e != nil {
			return e
		}
	}
	err := h.walkCanonical(evict, func(v row) error {
		if v.Observed < summaryCut {
			return nil
		}
		if pinned[v.ID] {
			return nil
		}
		d := v.Observed[:10]
		if v.Kind == "summary" {
			d = v.At[:10]
		}
		a := sums[d]
		if a == nil {
			a = &agg{counts: map[string]int{}, floors: map[string]string{}}
			sums[d] = a
		}
		a.ingest(v)
		if v.Kind == "summary" {
			var counts map[string]int
			_ = json.Unmarshal(encoded(v.Data["counts"]), &counts)
			for k, n := range counts {
				a.counts[k] += n
				a.count += n
			}
			var floors map[string]string
			_ = json.Unmarshal(encoded(v.Data["healthFloors"]), &floors)
			for k, value := range floors {
				if current, exists := a.floors[k]; value > current && (exists || len(a.floors) < 2048) {
					a.floors[k] = value
				}
			}
			if s, _ := v.Data["detailDroppedThrough"].(string); s > a.through {
				a.through = s
			}
		} else {
			label := v.Kind
			if v.Kind == "health" && v.Data["retentionUncertain"] == true {
				label = "healthReplayUncertain"
			}
			a.counts[label]++
			a.count++
			if v.Kind == "health" && v.Key != "" {
				if current, exists := a.floors[v.Key]; v.At > current && (exists || len(a.floors) < 2048) {
					a.floors[v.Key] = v.At
				}
			}
			if v.Observed > a.through {
				a.through = v.Observed
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var summaries []row
	for d, a := range sums {
		if a.count == 0 {
			continue
		}
		data := Data{"counts": a.counts, "detailDroppedThrough": a.through}
		if len(a.floors) > 0 && a.through >= detail {
			data["healthFloors"] = a.floors
		}
		a.finish(data)
		summaries = append(summaries, h.event("summary", d+"T00:00:00.000000000Z", a.through, "", data))
	}
	sort.Slice(summaries, func(i, j int) bool { return summaries[i].Observed > summaries[j].Observed })
	var extra bytes.Buffer
	if _, e := appendEncodedBatch(&extra, priority); e != nil {
		return e
	}
	// Summaries are bounded by actual compressed bytes too. Preserve the
	// latest rollups; report any rollup loss explicitly rather than
	// indefinitely blocking new observations when 90 days do not fit.
	summaryDropped := h.summaryDropped
	detailDropped := h.oldestDropped
	for _, v := range summaries {
		if cut, _ := v.Data["detailDroppedThrough"].(string); cut > detailDropped {
			detailDropped = cut
		}
		var block bytes.Buffer
		if _, e := appendRawBatch(&block, []row{v}); e != nil {
			if v.Observed > summaryDropped {
				summaryDropped = v.Observed
			}
			continue
		}
		if used+int64(extra.Len()+block.Len())+2048 > h.budget {
			if v.Observed > summaryDropped {
				summaryDropped = v.Observed
			}
			continue
		}
		extra.Write(block.Bytes())
	}
	if summaryDropped != "" {
		mark := h.event("coverage", ts, ts, "coverage:journal", Data{"stream": "journal", "state": "partial", "reason": "rollup_budget_limit", "summaryDroppedThrough": summaryDropped, "detailDroppedThrough": detailDropped})
		if _, e := appendRawBatch(&extra, []row{mark}); e != nil {
			return e
		}
	}
	if used+int64(extra.Len()) > h.budget {
		return errors.New("retention compaction cannot fit reserved evidence")
	}
	if e := ensureScratch(filepath.Dir(h.path), h.budget); e != nil {
		return e
	}
	dst, e := os.CreateTemp(filepath.Dir(h.path), ".recorder-compact-"+h.id+"-*")
	if e != nil {
		return e
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	if _, e = dst.Write(append([]byte(journalMagic), h.legacySHA[:]...)); e != nil {
		return e
	}
	src, e := os.Open(h.path)
	if e != nil {
		return e
	}
	written := int64(journalHeaderSize)
	for _, fm := range h.frames {
		if !keep[fm.offset] {
			continue
		}
		local, e := h.localLatest(src, fm)
		if e != nil {
			src.Close()
			return e
		}
		stale := false
		if _, e = readFrame(src, fm.offset, fm.size, h.id, false, func(v row) error {
			ok, e := h.canonical(src, v, local)
			if e != nil {
				return e
			}
			if !ok {
				stale = true
			}
			return nil
		}); e != nil {
			src.Close()
			return e
		}
		if !stale {
			if written+fm.size+int64(extra.Len()+len(payload)) > h.budget {
				src.Close()
				return errors.New("canonical compaction exceeds scratch budget")
			}
			if _, e = io.Copy(dst, io.NewSectionReader(src, fm.offset, fm.size)); e != nil {
				src.Close()
				return e
			}
			written += fm.size
		} else {
			var canonicalRows [][]byte
			if _, e = readFrame(src, fm.offset, fm.size, h.id, false, func(v row) error {
				ok, e := h.canonical(src, v, local)
				if e != nil {
					return e
				}
				if ok {
					canonicalRows = append(canonicalRows, encoded(v))
				}
				return nil
			}); e != nil {
				src.Close()
				return e
			}
			var encodedFrames bytes.Buffer
			if _, e = appendEncodedBatch(&encodedFrames, canonicalRows); e != nil {
				src.Close()
				return e
			}
			if written+int64(encodedFrames.Len()+extra.Len()+len(payload)) > h.budget {
				src.Close()
				return errors.New("canonical compaction exceeds scratch budget")
			}
			if _, e = dst.Write(encodedFrames.Bytes()); e != nil {
				src.Close()
				return e
			}
			written += int64(encodedFrames.Len())
		}
	}
	if written+int64(extra.Len()+len(payload)) > h.budget {
		src.Close()
		return errors.New("canonical compaction exceeds scratch budget")
	}
	src.Close()
	if _, e = dst.Write(extra.Bytes()); e != nil {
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
	if size > h.budget {
		return errors.New("compacted journal exceeds budget")
	}
	if e = dst.Close(); e != nil {
		return e
	}
	published, e := publishJournal(dst.Name(), h.path)
	if !published {
		return e
	}
	h.frames, h.size, h.day = frames, size, ts[:10]
	liveProviders, liveBytes, liveIncomplete := h.providerNames, h.providerNameBytes, h.providerCacheIncomplete
	liveStreams := h.streams
	h.indexError = h.index()
	if h.indexError == nil && h.pollAt != "" {
		h.providerNames, h.providerNameBytes, h.providerCacheIncomplete = liveProviders, liveBytes, liveIncomplete
		for k, v := range liveStreams {
			if v.At > h.streams[k].At {
				h.streams[k] = v
			}
		}
	}
	if e != nil {
		return e
	}
	return h.indexError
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
	h.Lock()
	defer h.Unlock()
	mask := uint16(0)
	if kind != "" {
		mask = kindBit(kind)
	}
	events, next, e := h.pageLocked(from, to, kind, cursor, limit, filters, false, mask)
	if e != nil {
		return nil, e
	}
	st := map[string]stream{}
	for k, v := range h.streams {
		st[k] = v
	}
	coverage := Data{"lastPollAt": h.pollAt, "streams": st, "detailDroppedThrough": h.oldestDropped, "summaryDroppedThrough": h.summaryDropped, "storageError": h.storageError, "connectionsSampled": st["connections"].State == "ok"}
	return Data{"version": 1, "events": events, "nextCursor": next, "coverage": coverage}, nil
}

// Directional bounded merge of immutable frames. Canonical revisions are
// checked against the whole journal before applying a cursor or a filter,
// so an older revision cannot reappear on a later page after compaction.
func (h *history) pageLocked(from, to, kind, cursor string, limit int, filters map[string]string, ascending bool, mask uint16) ([]Event, string, error) {
	if h.indexError != nil {
		return nil, "", h.indexError
	}
	f, e := os.Open(h.path)
	if e != nil {
		return nil, "", e
	}
	defer f.Close()
	return h.pageFile(f, from, to, kind, cursor, limit, filters, ascending, mask, nil)
}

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
	frames := append([]journalFrame{}, h.frames...)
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
		if (from != "" && fm.max < from) || (to != "" && fm.min > to) || (mask != 0 && fm.kinds&mask == 0) {
			continue
		}
		if cursor != "" && ((ascending && fm.max < boundary.Observed) || (!ascending && fm.min > boundary.Observed)) {
			continue
		}
		if more && list.Len() > 0 && ((ascending && fm.min > list.events[0].Observed) || (!ascending && fm.max < list.events[0].Observed)) {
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
		})
		if e != nil {
			return nil, "", e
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
