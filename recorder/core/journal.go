package recorder

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	journalMagic        = "ZRJ3\r\n"
	compactJournalMagic = "ZRJ4\r\n"
	journalHeaderSize   = len(journalMagic) + sha256.Size
	frameHeaderSize     = 12
	frameRawLimit       = 1 << 20
	frameTarget         = 256 << 10
)

type journalFrame struct {
	offset, size                int64
	min, max                    string
	minAt, maxAt                string
	customIDs                   bool
	healthMinAt, healthMaxAt    string
	kinds                       uint16
	count                       int
	bloom                       []uint64
	duplicates                  bool
	compact                     bool
	connectionBytes, otherBytes int64
}

func kindBit(k string) uint16 {
	switch k {
	case "operation":
		return 1
	case "group":
		return 2
	case "health":
		return 4
	case "connection":
		return 8
	case "provider":
		return 16
	case "controller":
		return 32
	case "coverage":
		return 64
	case "summary":
		return 128
	default:
		return 256
	}
}

func (f *journalFrame) bloomLocations(hash [12]byte, visit func(uint64) bool) bool {
	if len(f.bloom) == 0 {
		return true
	}
	n := uint64(len(f.bloom)) * 64
	a := binary.BigEndian.Uint64(hash[:8])
	b := uint64(binary.BigEndian.Uint32(hash[8:])) | 1
	for i := uint64(0); i < 4; i++ {
		if !visit((a + i*b) % n) {
			return false
		}
	}
	return true
}
func (f *journalFrame) maybe(hash [12]byte) bool {
	return f.bloomLocations(hash, func(k uint64) bool { return f.bloom[k/64]&(1<<(k%64)) != 0 })
}
func (f *journalFrame) observe(v row) {
	if len(f.bloom) > 0 {
		hash := lookupHash(v.ID)
		f.bloomLocations(hash, func(k uint64) bool { f.bloom[k/64] |= 1 << (k % 64); return true })
	}

	if f.min == "" || v.Observed < f.min {
		f.min = v.Observed
	}
	if v.Observed > f.max {
		f.max = v.Observed
	}
	if f.minAt == "" || v.At < f.minAt {
		f.minAt = v.At
	}
	if v.At > f.maxAt {
		f.maxAt = v.At
	}
	if v.Kind == "health" {
		if f.healthMinAt == "" || v.At < f.healthMinAt {
			f.healthMinAt = v.At
		}
		if v.At > f.healthMaxAt {
			f.healthMaxAt = v.At
		}
	}
	f.kinds |= kindBit(v.Kind)
	f.count++
}

func parseRow(line []byte, id string) (row, error) {
	var v row
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if e := d.Decode(&v); e != nil || v.Backend != id || len(v.Observed) < 10 || v.ID == "" || v.Data == nil || d.Decode(&struct{}{}) != io.EOF {
		return v, errors.New("invalid journal record")
	}
	// Logical ordering is defined on the recorder's fixed UTC timestamp
	// representation. An unorderable legacy record is preserved untouched
	// rather than silently misordered during migration.
	at, ae := date(v.At)
	observed, oe := date(v.Observed)
	if ae != nil || oe != nil || at != v.At || observed != v.Observed {
		return v, errors.New("noncanonical journal timestamp")
	}
	v.bytes = len(line)
	return v, nil
}

// Each batch is an independently checksummed gzip member. The bounded raw
// length protects even a corrupt file from allocating a decompression bomb.
var gzipWriters = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func writeFrame(w io.Writer, raw []byte, remaining ...int64) (int64, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	if len(raw) > frameRawLimit {
		return 0, errors.New("journal frame exceeds raw ceiling")
	}
	var compressed bytes.Buffer
	z := gzipWriters.Get().(*gzip.Writer)
	z.Reset(&compressed)
	defer func() { z.Reset(io.Discard); gzipWriters.Put(z) }()
	if _, e := z.Write(raw); e != nil {
		return 0, e
	}
	if e := z.Close(); e != nil {
		return 0, e
	}
	var hdr [frameHeaderSize]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(compressed.Len()))
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(raw)))
	binary.BigEndian.PutUint32(hdr[8:12], crc32.ChecksumIEEE(hdr[:8]))
	frameSize := int64(frameHeaderSize + compressed.Len())
	if len(remaining) > 0 && frameSize > remaining[0] {
		return 0, errors.New("compressed frame exceeds remaining migration budget; original left untouched")
	}
	if _, e := w.Write(hdr[:]); e != nil {
		return 0, e
	}
	if _, e := compressed.WriteTo(w); e != nil {
		return 0, e
	}
	return frameHeaderSize + int64(binary.BigEndian.Uint32(hdr[:4])), nil
}

// The frame envelope remains compatible with the original ZRJ3 gzip
// members. The high bit of the compressed length identifies a sealed
// Zstandard block; older readers reject it instead of misreading data.
func readFrameContent(r io.ReaderAt, offset, remaining int64, selection laneSelection) (journalFrame, framePayload, error) {
	f := journalFrame{offset: offset}
	var hdr [frameHeaderSize]byte
	if remaining < frameHeaderSize {
		return f, framePayload{}, io.ErrUnexpectedEOF
	}
	if _, e := r.ReadAt(hdr[:], offset); e != nil {
		return f, framePayload{}, e
	}
	if binary.BigEndian.Uint32(hdr[8:12]) != crc32.ChecksumIEEE(hdr[:8]) {
		return f, framePayload{}, errors.New("journal frame header checksum mismatch")
	}
	encodedSize := binary.BigEndian.Uint32(hdr[:4])
	f.compact = encodedSize&compactFrameFlag != 0
	n, raw := int64(encodedSize&^compactFrameFlag), int64(binary.BigEndian.Uint32(hdr[4:8]))
	limit, overhead := int64(frameRawLimit), int64(65536)
	if f.compact {
		limit, overhead = compactRawLimit, compactLaneOverhead
	}
	if n <= 0 || n > limit+overhead || raw <= 0 || raw > limit {
		return f, framePayload{}, errors.New("invalid journal frame size")
	}
	f.size = n + frameHeaderSize
	if f.size > remaining {
		return f, framePayload{}, io.ErrUnexpectedEOF
	}
	section := io.NewSectionReader(r, offset+frameHeaderSize, n)
	if f.compact {
		payload, e := readCompactFrame(section, &f, int(n), int(raw), selection)
		return f, payload, e
	}
	input := bufio.NewReader(section)
	z, e := gzip.NewReader(input)
	if e != nil {
		return f, framePayload{}, fmt.Errorf("invalid journal gzip header: %w", e)
	}
	defer z.Close()
	z.Multistream(false)
	data := make([]byte, int(raw))
	if _, e = io.ReadFull(z, data); e != nil {
		return f, framePayload{}, fmt.Errorf("invalid journal frame: %w", e)
	}
	var extra [1]byte
	if n, e := io.ReadFull(z, extra[:]); e != io.EOF || n != 0 {
		return f, framePayload{}, errors.New("journal frame raw length or checksum mismatch")
	}
	consumed, e := section.Seek(0, io.SeekCurrent)
	if e != nil || consumed-int64(input.Buffered()) != n {
		return f, framePayload{}, errors.New("journal frame compressed length mismatch")
	}
	return f, framePayload{raw: data}, nil
}

func readFrameRaw(r io.ReaderAt, offset, remaining int64) (journalFrame, []byte, error) {
	f, p, e := readFrameContent(r, offset, remaining, laneAll)
	return f, p.raw, e
}

func readFrame(r io.ReaderAt, offset, remaining int64, id string, buildIndex bool, visit func(row) error, masks ...uint16) (journalFrame, error) {
	selection := laneAll
	if !buildIndex {
		selection = selectLane(masks)
	}
	f, payload, e := readFrameContent(r, offset, remaining, selection)
	if e != nil {
		return f, e
	}
	if payload.selection != laneAll {
		return visitCompactLane(f, payload, id, visit)
	}
	return indexFrame(f, payload, id, buildIndex, visit)
}

func indexFrame(f journalFrame, payload framePayload, id string, buildIndex bool, visit func(row) error) (journalFrame, error) {
	data := payload.raw
	var local map[string]bool
	if buildIndex {
		f.bloom = make([]uint64, max(4, (len(data)/100*12+63)/64))
		local = map[string]bool{}
	}
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 || end+1 > frameRawLimit {
			return f, errors.New("incomplete or oversized journal row")
		}
		line := data[:end+1]
		data = data[end+1:]
		v, e := parseRow(line, id)
		if e != nil {
			return f, e
		}
		if f.compact && (f.count >= payload.count || connectionAt(payload.order, f.count) != (v.Kind == "connection")) {
			return f, errors.New("compact journal row differs from lane")
		}
		v.frameOffset, v.ordinal = f.offset, f.count
		if buildIndex {
			if local[v.ID] {
				f.duplicates = true
			}
			local[v.ID] = true
			if v.ID != digest(id+"|"+v.Kind+"|"+v.Key+"|"+v.At+"|"+string(encoded(v.Data))) {
				f.customIDs = true
			}
		}
		f.observe(v)
		if visit != nil {
			if e = visit(v); e != nil {
				return f, e
			}
		}
	}
	return f, nil
}

func fileSHA(path string) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	f, e := os.Open(path)
	if e != nil {
		return result, e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return result, e
	}
	copy(result[:], h.Sum(nil))
	return result, nil
}

func createJournal(path string, legacy [sha256.Size]byte) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".recorder-create-"+strings.TrimSuffix(filepath.Base(path), ".journal")+"-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, e = f.Write(append([]byte(compactJournalMagic), legacy[:]...)); e != nil {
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

func journalHeader(f *os.File) (string, [sha256.Size]byte, error) {
	var hash [sha256.Size]byte
	var hdr [journalHeaderSize]byte
	if _, e := f.ReadAt(hdr[:], 0); e != nil {
		return "", hash, e
	}
	magic := string(hdr[:len(journalMagic)])
	if magic != journalMagic && magic != compactJournalMagic {
		return "", hash, errors.New("unsupported journal format")
	}
	copy(hash[:], hdr[len(journalMagic):])
	return magic, hash, nil
}
func journalIdentity(f *os.File) ([sha256.Size]byte, error) {
	_, hash, e := journalHeader(f)
	return hash, e
}

// Import without changing the legacy file. The exclusive destination is
// published only after all original bytes round-trip through the new frames.
// If an old recorder changes the legacy authority after import, startup fails
// rather than silently choosing between two different histories.
func migrateJournal(path, legacy, id string, budget int64) error {
	src, e := os.Open(legacy)
	if e != nil {
		return e
	}
	defer src.Close()
	st, e := src.Stat()
	if e != nil {
		return e
	}
	if st.Size() > 1<<30+(4<<20) {
		return errors.New("legacy journal exceeds migration safety ceiling; increase budget explicitly")
	}
	// The original remains on disk; reserve space for the full bounded
	// candidate plus one maximum compaction scratch file.
	if e = ensureScratch(filepath.Dir(path), 2*budget); e != nil {
		return e
	}
	expected, e := fileSHA(legacy)
	if e != nil {
		return e
	}
	dst, e := os.CreateTemp(filepath.Dir(path), ".recorder-migrate-"+id+"-*")
	if e != nil {
		return e
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	if _, e = dst.Write(append([]byte(journalMagic), expected[:]...)); e != nil {
		return e
	}
	br := bufio.NewReader(src)
	var raw bytes.Buffer
	size := int64(journalHeaderSize)
	var sourceRows int
	flush := func() error { n, e := writeFrame(dst, raw.Bytes(), budget-size); size += n; raw.Reset(); return e }
	for {
		line, err := readBoundedLine(br)
		if err == io.EOF && len(line) == 0 {
			break
		}
		if err != nil {
			return errors.New("legacy journal has an incomplete row; original left untouched")
		}

		if _, e = parseRow(line, id); e != nil {
			return e
		}
		sourceRows++
		if raw.Len() > 0 && raw.Len()+len(line) > frameTarget {
			if e = flush(); e != nil {
				return e
			}
		}
		raw.Write(line)
	}
	if e = flush(); e != nil {
		return e
	}
	if size > budget {
		return errors.New("compressed legacy journal exceeds budget; original left untouched")
	}
	if e = dst.Sync(); e != nil {
		return e
	}
	// Validate the destination CRCs and row order independently. Also verify
	// the decompressed bytes, not just the number of events.
	verifyHash := sha256.New()
	count := 0
	for off := int64(journalHeaderSize); off < size; {
		fm, e := readFrame(dst, off, size-off, id, false, func(v row) error { count++; return nil })
		if e != nil {
			return e
		}
		_, raw, e := readFrameRaw(dst, off, fm.size)
		if e != nil {
			return e
		}
		verifyHash.Write(raw)
		off += fm.size
	}
	current, e := fileSHA(legacy)
	if e != nil || current != expected || !bytes.Equal(verifyHash.Sum(nil), expected[:]) || count != sourceRows {
		return errors.New("legacy journal changed or migration verification failed")
	}
	if e = dst.Close(); e != nil {
		return e
	}
	if _, e = os.Stat(path); !os.IsNotExist(e) {
		return errors.New("journal already exists")
	}
	_, e = publishJournal(dst.Name(), path)
	return e
}

// ReadSlice fragments are bounded before copying. Treat a missing newline
// as an incomplete legacy row rather than allocating an arbitrarily long line.
func readBoundedLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		fragment, e := br.ReadSlice('\n')
		if len(line)+len(fragment) > frameRawLimit {
			return nil, errors.New("legacy record exceeds frame ceiling; original left untouched")
		}
		line = append(line, fragment...)
		if e != bufio.ErrBufferFull {
			return line, e
		}
	}
}

func ensureScratch(dir string, bytes int64) error {
	free, e := availableSpace(dir)
	if e != nil {
		return fmt.Errorf("cannot check journal scratch space: %w", e)
	}
	if bytes < 0 || uint64(bytes) > free {
		return errors.New("insufficient free space for journal scratch; original left untouched")
	}
	return nil
}

// Preserve the exact physical suffix before any automatic tail repair. The
// suffix contains only this backend's private journal bytes and is not queried.
func preserveTornTail(path string, offset, length int64) error {
	if length <= 0 || length > compactRawLimit+compactLaneOverhead+frameHeaderSize {
		return errors.New("unexpected damaged tail length; original left untouched")
	}
	if e := ensureScratch(filepath.Dir(path), length); e != nil {
		return e
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	s := io.NewSectionReader(f, offset, length)
	hash := sha256.New()
	if _, e = io.Copy(hash, s); e != nil {
		return e
	}
	name := fmt.Sprintf("%s.torn-%x", path, hash.Sum(nil))
	if _, e = os.Stat(name); e == nil {
		old, e := fileSHA(name)
		if e != nil || !bytes.Equal(old[:], hash.Sum(nil)) {
			return errors.New("existing tail preservation file differs; original left untouched")
		}
		return nil
	} else if !os.IsNotExist(e) {
		return e
	}
	tmp, e := os.CreateTemp(filepath.Dir(path), ".recorder-tail-*")
	if e != nil {
		return e
	}
	defer tmp.Close()
	defer os.Remove(tmp.Name())
	if _, e = s.Seek(0, io.SeekStart); e != nil {
		return e
	}
	if _, e = io.Copy(tmp, s); e != nil {
		return e
	}
	if e = tmp.Sync(); e != nil {
		return e
	}
	if e = tmp.Close(); e != nil {
		return e
	}
	_, e = publishJournal(tmp.Name(), name)
	return e
}
func validateLegacy(path string, expected [sha256.Size]byte) error {
	_, e := os.Stat(path)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	got, e := fileSHA(path)
	if e != nil {
		return e
	}
	if got != expected {
		return errors.New("legacy journal changed after migration; reconcile offline before recording")
	}
	return nil
}

func scanFrames(f *os.File, id string, repairTail bool, visit func(row) error) ([]journalFrame, int64, error) {
	st, e := f.Stat()
	if e != nil {
		return nil, 0, e
	}
	var frames []journalFrame
	off := int64(journalHeaderSize)
	for off < st.Size() {
		fm, e := readFrame(f, off, st.Size()-off, id, true, nil)
		if e == io.ErrUnexpectedEOF && repairTail {
			// Leave the original intact. openHistory atomically replaces
			// the good prefix *and* an explicit repair marker.
			break
		}
		if e != nil {
			return nil, 0, e
		}
		if visit != nil {
			if _, e = readFrame(f, off, fm.size, id, false, visit); e != nil {
				return nil, 0, e
			}
		}
		frames = append(frames, fm)
		off += fm.size
	}
	return frames, off, nil
}

func appendRawBatch(w io.Writer, rows []row) (int64, error) {
	return appendBatch(w, len(rows), func(i int) []byte { return encoded(rows[i]) })
}
func appendEncodedBatch(w io.Writer, lines [][]byte) (int64, error) {
	return appendBatch(w, len(lines), func(i int) []byte { return lines[i] })
}
func appendBatch(w io.Writer, count int, lineAt func(int) []byte) (int64, error) {
	var raw bytes.Buffer
	var size int64
	flush := func() error { n, e := writeFrame(w, raw.Bytes()); size += n; raw.Reset(); return e }
	for i := 0; i < count; i++ {
		line := lineAt(i)
		if len(line)+1 > frameRawLimit {
			return size, errors.New("event exceeds journal frame ceiling")
		}
		if raw.Len() > 0 && raw.Len()+len(line)+1 > frameTarget {
			if e := flush(); e != nil {
				return size, e
			}
		}
		raw.Write(line)
		raw.WriteByte('\n')
	}
	return size, flush()
}

// Compare heterogeneous API objects without retaining serialized duplicates.
func equalData(a, b any) bool        { return bytes.Equal(encoded(a), encoded(b)) }
func validJournalKey(id string) bool { return len(id) == 24 && !strings.HasPrefix(id, "op:") }

// Called only after the OS lock is held and the authoritative journal is
// verified. Incomplete temporary files with no recognizable header are not
// removed: the recorder cannot establish their ownership.
func cleanupJournalTemps(dir, id string) {
	for _, prefix := range []string{".recorder-migrate-" + id + "-", ".recorder-compact-" + id + "-", ".recorder-create-" + id + "-"} {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), prefix) || !entry.Type().IsRegular() {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			f, e := os.Open(path)
			if e != nil {
				continue
			}
			var hdr [len(journalMagic)]byte
			_, e = io.ReadFull(f, hdr[:])
			f.Close()
			if e == nil && (string(hdr[:]) == journalMagic || string(hdr[:]) == compactJournalMagic) {
				_ = os.Remove(path)
			}
		}
	}
}

// Offline downgrade/export: verify each frame before copying its original
// record bytes, publish only to a previously absent path, never touch either
// authority journal. The same OS lock excludes a live recorder.
func exportLegacyJournal(dir string, b Backend, output string) error {
	if _, e := os.Stat(output); !os.IsNotExist(e) {
		return errors.New("export destination already exists or cannot be checked")
	}
	lock, e := lockJournal(filepath.Join(dir, b.ID+".lock"))
	if e != nil {
		return e
	}
	defer lock.Close()
	journalPath := filepath.Join(dir, b.ID+".journal")
	sources, e := offlineJournalSources(journalPath, b.ID)
	if e != nil {
		return e
	}
	first, e := os.Open(sources[0].path)
	if e != nil {
		return e
	}
	identity, e := journalIdentity(first)
	first.Close()
	if e != nil {
		return e
	}
	if e = validateLegacy(filepath.Join(dir, b.ID+".jsonl"), identity); e != nil {
		return e
	}
	if b.URL != "" {
		raw, e := os.ReadFile(filepath.Join(dir, b.ID+".authority"))
		if e != nil || string(raw) != b.URL {
			return errors.New("journal authority mismatch")
		}
	}
	dst, e := os.CreateTemp(filepath.Dir(output), ".recorder-export-*")
	if e != nil {
		return e
	}
	defer os.Remove(dst.Name())
	defer dst.Close()
	export := func(f *os.File) error {
		ident, e := journalIdentity(f)
		if e != nil || ident != identity {
			return errors.New("segment journal identity mismatch")
		}
		frames, _, e := scanFrames(f, b.ID, false, nil)
		if e != nil {
			return e
		}
		for _, fm := range frames {
			_, raw, e := readFrameRaw(f, fm.offset, fm.size)
			if e != nil {
				return e
			}
			if _, e = dst.Write(raw); e != nil {
				return e
			}
		}
		return nil
	}
	for _, source := range sources {
		f, e := os.Open(source.path)
		if e != nil {
			return e
		}
		e = export(f)
		f.Close()
		if e != nil {
			return e
		}
	}
	if e = dst.Sync(); e != nil {
		return e
	}
	if e = dst.Close(); e != nil {
		return e
	}
	// Link is an atomic no-replace publish on supported local filesystems.
	// Export on a filesystem without hard links is refused, not overwritten.
	return os.Link(dst.Name(), output)
}
