package recorder

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A logical frame offset orders sealed generations before the active tail.
// The stride exceeds the maximum supported physical journal size.
const segmentStride int64 = 1 << 40

type segmentMeta struct {
	Seq, Size                      int64
	Min, Max, HealthMin, HealthMax string
	MinAt, MaxAt                   string
	CustomIDs                      bool
	Kinds                          uint16
	Count                          int
	Legacy                         bool
	IndexBytes                     int64
}
type frameMeta struct {
	Offset, Size                   int64
	Min, Max, HealthMin, HealthMax string
	MinAt, MaxAt                   string
	CustomIDs                      bool
	Kinds                          uint16
	Count                          int
	Bloom                          []uint64
	Duplicates                     bool
	Compact                        bool
	ConnectionBytes, OtherBytes    int64
}

func describeFrame(f journalFrame) frameMeta {
	return frameMeta{Offset: f.offset, Size: f.size, Min: f.min, Max: f.max, HealthMin: f.healthMinAt, HealthMax: f.healthMaxAt, MinAt: f.minAt, MaxAt: f.maxAt, CustomIDs: f.customIDs, Kinds: f.kinds, Count: f.count, Bloom: f.bloom, Duplicates: f.duplicates, Compact: f.compact, ConnectionBytes: f.connectionBytes, OtherBytes: f.otherBytes}
}
func (v frameMeta) frame(base int64) journalFrame {
	return journalFrame{offset: base + v.Offset, size: v.Size, min: v.Min, max: v.Max, healthMinAt: v.HealthMin, healthMaxAt: v.HealthMax, minAt: v.MinAt, maxAt: v.MaxAt, customIDs: v.CustomIDs, kinds: v.Kinds, count: v.Count, bloom: v.Bloom, duplicates: v.Duplicates, compact: v.Compact, connectionBytes: v.ConnectionBytes, otherBytes: v.OtherBytes}
}

// Only the nonlegacy writer creates compact blocks. Their presence is
// durable provenance even when the optional segment index became unavailable.
func containsCompactFrame(frames []journalFrame) bool {
	for _, f := range frames {
		if f.compact {
			return true
		}
	}
	return false
}

func describeSegment(seq, size int64, legacy bool, frames []journalFrame) segmentMeta {
	m := segmentMeta{Seq: seq, Size: size, Legacy: legacy}
	for _, f := range frames {
		if m.Min == "" || f.min < m.Min {
			m.Min = f.min
		}
		if f.max > m.Max {
			m.Max = f.max
		}
		if f.healthMinAt != "" && (m.HealthMin == "" || f.healthMinAt < m.HealthMin) {
			m.HealthMin = f.healthMinAt
		}
		if f.healthMaxAt > m.HealthMax {
			m.HealthMax = f.healthMaxAt
		}
		if m.MinAt == "" || f.minAt < m.MinAt {
			m.MinAt = f.minAt
		}
		if f.maxAt > m.MaxAt {
			m.MaxAt = f.maxAt
		}
		m.CustomIDs = m.CustomIDs || f.customIDs
		m.Kinds |= f.kinds
		m.Count += f.count
	}
	return m
}
func (m segmentMeta) frame() journalFrame {
	return journalFrame{offset: m.Seq * segmentStride, size: m.Size, min: m.Min, max: m.Max, healthMinAt: m.HealthMin, healthMaxAt: m.HealthMax, minAt: m.MinAt, maxAt: m.MaxAt, customIDs: m.CustomIDs, kinds: m.Kinds, count: m.Count}
}
func (h *history) segmentDir() string { return h.path + ".segments" }
func segmentPath(dir string, seq int64) string {
	return filepath.Join(dir, fmt.Sprintf("%016x.zrj", seq))
}
func (h *history) archiveBytes() int64 {
	var n int64
	for _, s := range h.segments {
		n += s.Size + s.IndexBytes
	}
	return n
}
func loadSegmentIndex(path string, seq int64, size int64, withFrames bool) (segmentMeta, []journalFrame, error) {
	f, e := os.Open(path + ".idx")
	if e != nil {
		return segmentMeta{}, nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return segmentMeta{}, nil, e
	}
	dec := gob.NewDecoder(f)
	var m segmentMeta
	if e = dec.Decode(&m); e != nil {
		return m, nil, e
	}
	if m.Seq != seq || m.Size != size || m.Count < 0 || m.IndexBytes != 0 {
		return m, nil, errors.New("invalid segment index")
	}
	m.IndexBytes = st.Size()
	if !withFrames {
		return m, nil, nil
	}
	var rows []frameMeta
	if e = dec.Decode(&rows); e != nil {
		return m, nil, e
	}
	fs := make([]journalFrame, 0, len(rows))
	off := int64(journalHeaderSize)
	count := 0
	for _, r := range rows {
		if r.Offset != off || r.Size <= 0 || off+r.Size > size ||
			(r.Compact && (r.ConnectionBytes <= 0 || r.ConnectionBytes > r.Size || r.OtherBytes <= 0 || r.OtherBytes > r.Size)) ||
			(!r.Compact && (r.ConnectionBytes != 0 || r.OtherBytes != 0)) {
			return m, nil, errors.New("invalid segment frame index")
		}
		off += r.Size
		count += r.Count
		fs = append(fs, r.frame(seq*segmentStride))
	}
	if off != size || count != m.Count {
		return m, nil, errors.New("incomplete segment index")
	}
	return m, fs, nil
}
func writeSegmentIndex(path string, m segmentMeta, frames []journalFrame) error {
	dst, e := os.CreateTemp(filepath.Dir(path), ".index-*")
	if e != nil {
		return e
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	enc := gob.NewEncoder(dst)
	m.IndexBytes = 0
	if e = enc.Encode(m); e != nil {
		return e
	}
	rows := make([]frameMeta, 0, len(frames))
	for _, f := range frames {
		rows = append(rows, describeFrame(f))
	}
	if e = enc.Encode(rows); e != nil {
		return e
	}
	if e = dst.Sync(); e != nil {
		return e
	}
	if e = dst.Close(); e != nil {
		return e
	}
	_, e = publishJournal(dst.Name(), path+".idx")
	return e
}

// Indexes are derived from validated immutable ZRJ3 files. A missing index
// (e.g. a crash after publication) is rebuilt without modifying data.
func inspectSegment(path, id string, seq, size int64, withFrames bool) (segmentMeta, []journalFrame, error) {
	m, frames, e := loadSegmentIndex(path, seq, size, withFrames)
	if e == nil {
		return m, frames, nil
	}
	f, e := os.Open(path)
	if e != nil {
		return m, nil, e
	}
	defer f.Close()
	if _, e = journalIdentity(f); e != nil {
		return m, nil, e
	}
	fs, n, e := scanFrames(f, id, false, nil)
	if e != nil {
		return m, nil, e
	}
	if n != size {
		return m, nil, errors.New("segment size mismatch")
	}
	m = describeSegment(seq, size, !containsCompactFrame(fs), fs)
	if st, se := os.Stat(path + ".idx"); se == nil {
		m.IndexBytes = st.Size()
	}
	if !withFrames {
		return m, nil, nil
	}
	for i := range fs {
		fs[i].offset += seq * segmentStride
	}
	return m, fs, nil
}
func listSegments(path, id string) ([]segmentMeta, error) {
	dir := path + ".segments"
	entries, e := os.ReadDir(dir)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var out []segmentMeta
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".zrj") {
			continue
		}
		seq, e := strconv.ParseInt(strings.TrimSuffix(entry.Name(), ".zrj"), 16, 64)
		if e != nil || seq < 0 || seq > 1<<22 {
			return nil, errors.New("invalid segment sequence")
		}
		st, e := entry.Info()
		if e != nil {
			return nil, e
		}
		m, _, e := inspectSegment(filepath.Join(dir, entry.Name()), id, seq, st.Size(), false)
		if e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

type segmentReader struct {
	dir     string
	seq     int64
	active  io.ReaderAt
	file    *os.File
	fileSeq int64
}

func (r *segmentReader) ReadAt(p []byte, offset int64) (int, error) {
	seq, off := offset/segmentStride, offset%segmentStride
	if seq == r.seq {
		return r.active.ReadAt(p, off)
	}
	if r.file == nil || r.fileSeq != seq {
		if r.file != nil {
			r.file.Close()
			r.file = nil
		}
		f, e := os.Open(segmentPath(r.dir, seq))
		if e != nil {
			return 0, e
		}
		r.file, r.fileSeq = f, seq
	}
	return r.file.ReadAt(p, off)
}
func (r *segmentReader) Close() {
	if r.file != nil {
		r.file.Close()
		r.file = nil
	}
}

// Frame groups provide a bounded read-side index. Only the group currently
// being inspected is expanded from its immutable on-disk index.
type frameGroup struct {
	meta   segmentMeta
	active bool
}

func (h *history) frameGroups() []frameGroup {
	groups := make([]frameGroup, 0, len(h.segments)+1)
	for _, m := range h.segments {
		groups = append(groups, frameGroup{meta: m})
	}
	m := describeSegment(h.seq, h.size, h.legacyActive, h.frames)
	if len(h.frames) > 0 {
		groups = append(groups, frameGroup{m, true})
	}
	return groups
}
func (h *history) groupFrames(g frameGroup) ([]journalFrame, error) {
	if g.active {
		fs := append([]journalFrame(nil), h.frames...)
		for i := range fs {
			fs[i].offset += h.seq * segmentStride
		}
		return fs, nil
	}
	if h.frameCacheValid && h.frameCacheSeq == g.meta.Seq {
		return append([]journalFrame(nil), h.frameCache...), nil
	}
	_, fs, e := inspectSegment(segmentPath(h.segmentDir(), g.meta.Seq), h.id, g.meta.Seq, g.meta.Size, true)
	if e != nil {
		return nil, e
	}
	h.frameCache, h.frameCacheSeq, h.frameCacheValid = fs, g.meta.Seq, true
	return append([]journalFrame(nil), fs...), nil
}
func (h *history) eachFrame(match func(journalFrame) bool, reverse bool, visit func(journalFrame) error) error {
	groups := h.frameGroups()
	if reverse {
		for i, j := 0, len(groups)-1; i < j; i, j = i+1, j-1 {
			groups[i], groups[j] = groups[j], groups[i]
		}
	}
	for _, g := range groups {
		if !match(g.meta.frame()) {
			continue
		}
		fs, e := h.groupFrames(g)
		if e != nil {
			return e
		}
		if reverse {
			for i, j := 0, len(fs)-1; i < j; i, j = i+1, j-1 {
				fs[i], fs[j] = fs[j], fs[i]
			}
		}
		for _, f := range fs {
			if match(f) {
				if e = visit(f); e != nil {
					return e
				}
			}
		}
	}
	return nil
}
func (h *history) openReader() (*segmentReader, func(), error) {
	if h.reader != nil {
		return h.reader, func() {}, nil
	}
	f, e := os.Open(h.path)
	if e != nil {
		return nil, nil, e
	}
	r := &segmentReader{dir: h.segmentDir(), seq: h.seq, active: f}
	return r, func() { r.Close(); f.Close() }, nil
}

// A read snapshot keeps only the bounded active tail in memory. Immutable
// segments remain on disk; the writer defers deleting them until readers
// release their leases.
func (h *history) snapshot(ctx context.Context) (*history, func(), error) {
	for !h.TryLock() {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer h.Unlock()
	if e := ctx.Err(); e != nil {
		return nil, nil, e
	}
	if h.indexError != nil {
		return nil, nil, h.indexError
	}
	f, e := os.Open(h.path)
	if e != nil {
		return nil, nil, e
	}
	raw := make([]byte, h.size)
	_, e = io.ReadFull(f, raw)
	f.Close()
	if e != nil {
		return nil, nil, e
	}
	v := &history{id: h.id, path: h.path, budget: h.budget, size: h.size, frames: append([]journalFrame(nil), h.frames...), segments: append([]segmentMeta(nil), h.segments...), seq: h.seq, legacyActive: h.legacyActive, oldestDropped: h.oldestDropped, summaryDropped: max(h.summaryDropped, h.pendingSummary), storageError: h.storageError, pollAt: h.pollAt, streams: map[string]stream{}}
	for k, s := range h.streams {
		v.streams[k] = s
	}
	v.revisionFloors = map[string]revisionFloor{}
	for id, cut := range h.revisionFloors {
		v.revisionFloors[id] = cut
	}
	v.snapshotBytes = h.totalBytes()
	v.reader = &segmentReader{dir: h.segmentDir(), seq: h.seq, active: bytes.NewReader(raw)}
	h.readers++
	return v, func() { v.reader.Close(); h.Lock(); h.readers--; h.Unlock() }, nil
}
func (h *history) walkMatching(ctx context.Context, match func(journalFrame) bool, visit func(row) error, masks ...uint16) error {
	scan := &journalScanBudget{ctx: ctx, bytes: math.MaxInt64, frames: math.MaxInt}
	return h.eachFrame(match, false, func(fm journalFrame) error { return h.walkCanonicalBounded([]journalFrame{fm}, visit, scan, masks...) })
}

func (h *history) activeLimit() int64 { return min(int64(4<<20), max(int64(8192), h.budget/8)) }
func supportBytes(path string) int64 {
	var n int64
	for _, suffix := range []string{".checkpoint", ".retention"} {
		if st, e := os.Stat(path + suffix); e == nil {
			n += st.Size()
		}
	}
	return n
}
func (h *history) totalBytes() int64 { return h.size + h.archiveBytes() + supportBytes(h.path) }

func (h *history) shouldSeal(payload int64, ts string) bool {
	if len(h.frames) == 0 {
		return false
	}
	return h.size+payload > h.activeLimit() || h.frames[0].min[:13] != ts[:13]
}
func (h *history) sealActive() error {
	if len(h.frames) == 0 {
		return nil
	}
	if h.legacyActive && len(h.segments) == 0 && h.size > h.activeLimit() {
		return h.migrateLegacySegments()
	}
	if e := h.compactActive(); e != nil {
		return e
	}
	dir := h.segmentDir()
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	path := segmentPath(dir, h.seq)
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		return errors.New("segment destination exists")
	}
	m := describeSegment(h.seq, h.size, h.legacyActive, h.frames)
	if e := writeSegmentIndex(path, m, h.frames); e != nil {
		return e
	}
	st, e := os.Stat(path + ".idx")
	if e != nil {
		return e
	}
	m.IndexBytes = st.Size()
	if h.readers > 0 && h.totalBytes()+m.IndexBytes+int64(journalHeaderSize) > h.budget {
		_ = os.Remove(path + ".idx")
		return errors.New("journal retention waiting for active query")
	}
	published, e := publishJournal(h.path, path)
	if !published {
		return e
	}
	h.segments = append(h.segments, m)
	h.seq++
	h.frames = nil
	h.size = int64(journalHeaderSize)
	h.legacyActive = false
	// If publication completed before a crash, startup finds the sealed
	// segment and creates the missing active tail using its identity.
	if ce := createJournal(h.path, h.legacySHA); ce != nil {
		return ce
	}
	h.saveCheckpoint()
	return e
}

type retentionMark struct {
	Detail, Summary string
	PendingSummary  string
	Revisions       map[string]revisionFloor
}

func (h *history) saveRetention(mark retentionMark) error {
	mark.Revisions = h.revisionFloors
	mark.PendingSummary = h.pendingSummary
	return atomicSegmentFile(h.path+".retention", func(w io.Writer) error { return json.NewEncoder(w).Encode(mark) })
}

// Clear the conservative interruption watermark only after the retained
// evidence has been synced and indexed by the ordinary append path.
func (h *history) finishPressure() error {
	if h.pendingSummary == "" {
		return nil
	}
	pending := h.pendingSummary
	h.pendingSummary = ""
	if e := h.saveRetention(retentionMark{Detail: h.oldestDropped, Summary: h.summaryDropped}); e != nil {
		h.pendingSummary = pending
		return e
	}
	return nil
}
func (h *history) loadRetention() error {
	raw, e := os.ReadFile(h.path + ".retention")
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var m retentionMark
	if e = json.Unmarshal(raw, &m); e != nil {
		return e
	}
	h.oldestDropped = max(h.oldestDropped, m.Detail)
	h.summaryDropped = max(h.summaryDropped, m.Summary, m.PendingSummary)
	h.revisionFloors = m.Revisions
	return nil
}
func atomicSegmentFile(path string, write func(io.Writer) error) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".recorder-segment-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = write(f); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	_, e = publishJournal(f.Name(), path)
	return e
}

// Capacity pressure may retain compact evidence from an evicted segment,
// but age expiration simply removes the immutable segment. These summaries
// never represent the exact history; the durable watermark records the loss.
type pressureEvidence struct {
	sparse  []row
	bytes   int
	rollups map[string]*dayRollup
	through map[string]string
	counts  map[string]map[string]int
	saved   map[string]bool
}

func (h *history) collectPressure(s segmentMeta, evidence *pressureEvidence, limit int) error {
	fs, e := h.groupFrames(frameGroup{meta: s})
	if e != nil {
		return e
	}
	return h.walkCanonical(fs, func(v row) error {
		if evidence.saved[v.ID] {
			return nil
		}
		// Do not count a retained exact observation a second time in a
		// summary. Sparse receipts and incidents are kept when they fit.
		if important(v) && evidence.bytes+len(encoded(v))+1 <= limit/2 {
			evidence.sparse = append(evidence.sparse, v)
			evidence.bytes += len(encoded(v)) + 1
			evidence.saved[v.ID] = true
			return nil
		}
		day := v.Observed[:10]
		if v.Kind == "summary" {
			day = v.At[:10]
		}
		if evidence.rollups[day] == nil {
			evidence.rollups[day] = &dayRollup{}
			evidence.counts[day] = map[string]int{}
		}
		evidence.rollups[day].ingest(v)
		evidence.through[day] = max(evidence.through[day], v.Observed)
		if v.Kind == "summary" {
			var counts map[string]int
			_ = json.Unmarshal(encoded(v.Data["counts"]), &counts)
			for k, n := range counts {
				evidence.counts[day][k] += n
			}
			if cut, _ := v.Data["detailDroppedThrough"].(string); cut > evidence.through[day] {
				evidence.through[day] = cut
			}
		} else {
			label := v.Kind
			if label == "health" && v.Data["retentionUncertain"] == true {
				label = "healthReplayUncertain"
			}
			evidence.counts[day][label]++
		}
		return nil
	})
}

// Physical retention cannot resurrect an older revision whose canonical
// version is in the departing segment (e.g. after a clock correction).
// Keep only the sparse identities that actually have another retained row.
type revisionFloor struct{ Observed, Expires string }

func (h *history) retireRevision(v row, expires string) {
	if h.revisionFloors == nil {
		h.revisionFloors = map[string]revisionFloor{}
	}
	old := h.revisionFloors[v.ID]
	h.revisionFloors[v.ID] = revisionFloor{Observed: max(old.Observed, v.Observed), Expires: max(old.Expires, expires)}
}
func (h *history) recordRetiredRevisions(s segmentMeta, expires string) error {
	if !s.Legacy && s.Kinds&kindBit("operation") == 0 {
		return nil
	}
	fs, e := h.groupFrames(frameGroup{meta: s})
	if e != nil {
		return e
	}
	f, close, e := h.openReader()
	if e != nil {
		return e
	}
	defer close()
	var masks []uint16
	if !s.Legacy {
		masks = []uint16{kindBit("operation")}
	}
	return h.walkCanonical(fs, func(v row) error {
		// Operation IDs can be revised by later receipts, even after their
		// data aged out. Retain only a timestamp floor for the same retention
		// interval. Other legacy IDs need a floor only if an older row exists.
		if v.Kind == "operation" {
			h.retireRevision(v, expires)
			return nil
		}
		hash := lookupHash(v.ID)
		generated := v.ID == digest(h.id+"|"+v.Kind+"|"+v.Key+"|"+v.At+"|"+string(encoded(v.Data)))
		e := h.eachFrame(func(fm journalFrame) bool {
			return fm.offset/segmentStride != s.Seq && fm.min < v.Observed && (!generated || fm.customIDs || fm.minAt == "" || (v.At >= fm.minAt && v.At <= fm.maxAt)) && fm.maybe(hash)
		}, false, func(fm journalFrame) error {
			found := false
			_, e := readFrame(f, fm.offset, fm.size, h.id, false, func(old row) error {
				if old.ID == v.ID && old.Observed < v.Observed {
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
			h.retireRevision(v, expires)
			return nil
		}
		return e
	}, masks...)
}
func (h *history) expireSegments(ts string, incoming int64) ([]row, error) {
	now, _ := time.Parse(time.RFC3339Nano, ts)
	cut := timestamp(now.Add(-90 * 24 * time.Hour))
	expires := timestamp(now.Add(90 * 24 * time.Hour))
	pruned := false
	for id, floor := range h.revisionFloors {
		if floor.Expires < ts {
			delete(h.revisionFloors, id)
			pruned = true
		}
	}
	if pruned {
		if e := h.saveRetention(retentionMark{Detail: h.oldestDropped, Summary: h.summaryDropped}); e != nil {
			return nil, e
		}
	}
	if h.readers > 0 {
		if h.totalBytes()+incoming > h.budget {
			return nil, errors.New("journal retention waiting for active query")
		}
		return nil, nil
	}
	reserve := int(min(h.budget/8, int64(1<<20)))
	evidence := pressureEvidence{rollups: map[string]*dayRollup{}, through: map[string]string{}, counts: map[string]map[string]int{}, saved: map[string]bool{}}
	pressure := h.totalBytes()+incoming > h.budget
	target := h.budget
	if pressure {
		target -= int64(reserve)
	}
	for len(h.segments) > 0 {
		s := h.segments[0]
		aged := s.Max < cut
		if !aged && h.totalBytes()+incoming <= target {
			break
		}
		if !aged {
			if e := h.collectPressure(s, &evidence, reserve); e != nil {
				return nil, e
			}
		}
		if e := h.recordRetiredRevisions(s, expires); e != nil {
			return nil, e
		}
		mark := retentionMark{Detail: max(h.oldestDropped, s.Max), Summary: h.summaryDropped}
		if aged && s.Kinds&kindBit("summary") != 0 {
			mark.Summary = max(mark.Summary, s.Max)
		}
		priorPending := h.pendingSummary
		if !aged {
			h.pendingSummary = max(h.pendingSummary, s.Max)
		}
		if e := h.saveRetention(mark); e != nil {
			h.pendingSummary = priorPending
			return nil, e
		}
		if e := os.Remove(segmentPath(h.segmentDir(), s.Seq)); e != nil {
			return nil, e
		}
		_ = os.Remove(segmentPath(h.segmentDir(), s.Seq) + ".idx")
		h.segments = h.segments[1:]
		h.oldestDropped, h.summaryDropped = mark.Detail, mark.Summary
		h.rowCount -= s.Count
		for k, v := range h.last {
			if v.Observed <= mark.Detail {
				delete(h.last, k)
			}
		}
		h.recent = map[[12]byte]struct{}{}
		h.recentNext, h.recentCount = 0, 0
	}
	if h.totalBytes()+incoming > h.budget {
		return nil, errors.New("journal batch exceeds remaining budget")
	}
	var days []string
	for day := range evidence.rollups {
		days = append(days, day)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(days)))
	for _, day := range days {
		data := Data{"detailDroppedThrough": evidence.through[day], "counts": evidence.counts[day]}
		evidence.rollups[day].finish(data)
		v := h.event("summary", day+"T00:00:00.000000000Z", evidence.through[day], "", data)
		n := len(encoded(v)) + 1
		if evidence.bytes+n <= reserve {
			evidence.sparse = append(evidence.sparse, v)
			evidence.bytes += n
		} else {
			h.summaryDropped = max(h.summaryDropped, evidence.through[day])
		}
	}
	if len(days) > 0 {
		if e := h.saveRetention(retentionMark{Detail: h.oldestDropped, Summary: h.summaryDropped}); e != nil {
			return nil, e
		}
	}
	return evidence.sparse, nil
}

type segmentCheckpoint struct {
	Seq                int64
	Last               map[string]stateRef
	ProviderNames      map[string]bool
	ProviderBytes      int
	ProviderIncomplete bool
	Streams            map[string]stream
	HealthFloors       map[string]string
	Detail, Summary    string
}

func (h *history) saveCheckpoint() {
	cp := segmentCheckpoint{h.seq - 1, h.last, h.providerNames, h.providerNameBytes, h.providerCacheIncomplete, h.streams, h.healthFloors, h.oldestDropped, h.summaryDropped}
	var raw bytes.Buffer
	path := h.path + ".checkpoint"
	if e := gob.NewEncoder(&raw).Encode(cp); e != nil {
		return
	}
	old := int64(0)
	if st, e := os.Stat(path); e == nil {
		old = st.Size()
	}
	if int64(raw.Len()) > h.budget/8 || h.totalBytes()-old+int64(raw.Len()) > h.budget {
		// Optional derived cache is not allowed to displace retained rows.
		_ = os.Remove(path)
		return
	}
	_ = atomicSegmentFile(path, func(w io.Writer) error { _, e := w.Write(raw.Bytes()); return e })
}
func (h *history) restoreCheckpoint() bool {
	if len(h.segments) == 0 {
		return false
	}
	f, e := os.Open(h.path + ".checkpoint")
	if e != nil {
		return false
	}
	defer f.Close()
	var cp segmentCheckpoint
	if gob.NewDecoder(f).Decode(&cp) != nil || cp.Seq != h.seq-1 || cp.Last == nil || cp.ProviderNames == nil || cp.Streams == nil || cp.HealthFloors == nil {
		return false
	}
	h.last, h.providerNames, h.providerNameBytes, h.providerCacheIncomplete, h.streams, h.healthFloors = cp.Last, cp.ProviderNames, cp.ProviderBytes, cp.ProviderIncomplete, cp.Streams, cp.HealthFloors
	h.oldestDropped, h.summaryDropped = cp.Detail, cp.Summary
	for _, s := range h.segments {
		h.rowCount += s.Count
	}
	return true
}

func (h *history) retentionStatus() Data {
	earliest, latest := "", ""
	for _, g := range h.frameGroups() {
		if earliest == "" || g.meta.Min < earliest {
			earliest = g.meta.Min
		}
		if g.meta.Max > latest {
			latest = g.meta.Max
		}
	}
	// Older sparse evidence and summaries can remain visible before an
	// explicit detail-loss boundary. This is not a continuity assertion.
	return Data{"targetDays": 90, "earliestRetainedAt": earliest, "latestRetainedAt": latest, "detailCoverageFloor": max(earliest, h.oldestDropped), "bytes": h.snapshotBytes, "budgetBytes": h.budget, "sealedSegments": len(h.segments)}
}
