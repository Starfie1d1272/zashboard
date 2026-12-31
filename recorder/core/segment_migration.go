package recorder

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type legacySegmentMigration struct {
	ID            string
	Size          int64
	SHA, Identity [32]byte
	Segments      int
	Magic         string
}

func migrationMarker(path string) string { return filepath.Join(path+".segments", "migration.json") }

// Stage contiguous, already-compressed ZRJ3 frames. The source is untouched
// until every segment has been read back and the complete archive hash agrees.
func (h *history) stageLegacySegments() error {
	if len(h.segments) > 0 || !h.legacyActive || len(h.frames) == 0 {
		return errors.New("not a legacy journal")
	}
	parent := filepath.Dir(h.path)
	dest := h.segmentDir()
	if _, e := os.Stat(dest); e == nil {
		if e = os.Remove(dest); e != nil {
			return errors.New("segment directory is not empty")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	var scratch int64 = h.size
	for _, f := range h.frames {
		scratch += int64(len(f.bloom)*8 + 256)
	}
	if e := ensureScratch(parent, scratch); e != nil {
		return e
	}
	stage, e := os.MkdirTemp(parent, ".recorder-segment-migrate-"+h.id+"-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	src, e := os.Open(h.path)
	if e != nil {
		return e
	}
	defer src.Close()
	magic, identity, e := journalHeader(src)
	if e != nil {
		return e
	}
	original, e := fileSHA(h.path)
	if e != nil {
		return e
	}
	var total int64 = int64(journalHeaderSize) + supportBytes(h.path)
	var seq int64
	for lo := 0; lo < len(h.frames); {
		hi := lo + 1
		n := h.frames[lo].size
		for hi < len(h.frames) && n+h.frames[hi].size <= h.activeLimit() && h.frames[hi].min[:13] == h.frames[lo].min[:13] {
			n += h.frames[hi].size
			hi++
		}
		path := segmentPath(stage, seq)
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e != nil {
			return e
		}
		_, e = f.Write(append([]byte(magic), identity[:]...))
		if e == nil {
			_, e = io.CopyN(f, io.NewSectionReader(src, h.frames[lo].offset, n), n)
		}
		if e == nil {
			e = f.Sync()
		}
		if e != nil {
			f.Close()
			return e
		}
		fs, size, e := scanFrames(f, h.id, false, nil)
		f.Close()
		if e != nil {
			return e
		}
		if size != n+int64(journalHeaderSize) || len(fs) != hi-lo {
			return errors.New("segment migration frame boundary mismatch")
		}
		if e = writeSegmentIndex(path, describeSegment(seq, size, true, fs), fs); e != nil {
			return e
		}
		st, e := os.Stat(path + ".idx")
		if e != nil {
			return e
		}
		total += size + st.Size()
		if total > h.budget {
			return errors.New("increase budget to migrate retained journal and segment indexes without losing history")
		}
		seq++
		lo = hi
	}
	m := legacySegmentMigration{ID: h.id, Size: h.size, SHA: original, Identity: identity, Segments: int(seq), Magic: magic}
	if e = atomicSegmentFile(filepath.Join(stage, "migration.json"), func(w io.Writer) error { return json.NewEncoder(w).Encode(m) }); e != nil {
		return e
	}
	// Validate concatenated physical frames against the original byte hash.
	if e = verifyMigratedSegments(stage, m); e != nil {
		return e
	}
	src.Close()
	published, e := publishJournal(stage, dest)
	if !published {
		return e
	}
	return e
}
func verifyMigratedSegments(dir string, m legacySegmentMigration) error {
	hash := sha256.New()
	magic := m.Magic
	if magic == "" { // a marker published by the ZRJ3 writer
		magic = journalMagic
	}
	if magic != journalMagic && magic != compactJournalMagic {
		return errors.New("invalid migration journal format")
	}
	hash.Write(append([]byte(magic), m.Identity[:]...))
	n := int64(journalHeaderSize)
	for i := 0; i < m.Segments; i++ {
		path := segmentPath(dir, int64(i))
		f, e := os.Open(path)
		if e != nil {
			return e
		}
		format, ident, e := journalHeader(f)
		if e != nil || ident != m.Identity || format != magic {
			f.Close()
			return errors.New("migrated segment identity mismatch")
		}
		st, e := f.Stat()
		if e != nil {
			f.Close()
			return e
		}
		_, e = io.Copy(hash, io.NewSectionReader(f, int64(journalHeaderSize), st.Size()-int64(journalHeaderSize)))
		f.Close()
		if e != nil {
			return e
		}
		n += st.Size() - int64(journalHeaderSize)
	}
	if n != m.Size || !bytes.Equal(hash.Sum(nil), m.SHA[:]) {
		return errors.New("migrated ZRJ3 frames differ from original")
	}
	return nil
}

// Complete an interrupted publication before listing either generation.
// An active file with different nonempty content is not silently discarded.
func pendingLegacySegments(path, id string) (*legacySegmentMigration, error) {
	marker := migrationMarker(path)
	raw, e := os.ReadFile(marker)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var m legacySegmentMigration
	if e = json.Unmarshal(raw, &m); e != nil || m.ID != id || m.Segments < 1 {
		return nil, errors.New("invalid segment migration marker")
	}
	if e = verifyMigratedSegments(path+".segments", m); e != nil {
		return nil, e
	}
	if st, e := os.Stat(path); e == nil {
		if st.Size() == m.Size {
			got, e := fileSHA(path)
			if e != nil {
				return nil, e
			}
			if got != m.SHA {
				return nil, errors.New("original journal changed during migration")
			}
		} else if st.Size() != int64(journalHeaderSize) {
			return nil, errors.New("active journal changed during migration")
		} else {
			f, e := os.Open(path)
			if e != nil {
				return nil, e
			}
			ident, e := journalIdentity(f)
			f.Close()
			if e != nil || ident != m.Identity {
				return nil, errors.New("active journal identity changed during migration")
			}
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	return &m, nil
}
func finishLegacySegments(path, id string) error {
	m, e := pendingLegacySegments(path, id)
	if e != nil || m == nil {
		return e
	}
	if e = atomicSegmentFile(path, func(w io.Writer) error {
		_, e := w.Write(append([]byte(compactJournalMagic), m.Identity[:]...))
		return e
	}); e != nil {
		return e
	}
	return os.Remove(migrationMarker(path))
}

type offlineJournalSource struct {
	path       string
	indexBytes int64
}

// Caller holds the backend writer lock. During interrupted publication the
// verified archives are the retained generation, and the original active
// file is a temporary duplicate, not another source of observations.
func offlineJournalSources(path, id string) ([]offlineJournalSource, error) {
	pending, e := pendingLegacySegments(path, id)
	if e != nil {
		return nil, e
	}
	segments, e := listSegments(path, id)
	if e != nil {
		return nil, e
	}
	var files []offlineJournalSource
	for _, m := range segments {
		files = append(files, offlineJournalSource{segmentPath(path+".segments", m.Seq), m.IndexBytes})
	}
	if pending != nil {
		if len(segments) != pending.Segments {
			return nil, errors.New("unexpected segment migration generation")
		}
		return files, nil
	}
	if _, e = os.Stat(path); e != nil {
		return nil, e
	}
	return append(files, offlineJournalSource{path, 0}), nil
}
func cleanupSegmentMigration(path, id string) {
	parent := filepath.Dir(path)
	entries, _ := os.ReadDir(parent)
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".recorder-segment-migrate-"+id+"-") {
			_ = os.RemoveAll(filepath.Join(parent, entry.Name()))
		}
	}
}
func (h *history) migrateLegacySegments() error {
	if e := h.stageLegacySegments(); e != nil {
		return e
	}
	if e := finishLegacySegments(h.path, h.id); e != nil {
		return e
	}
	ss, e := listSegments(h.path, h.id)
	if e != nil {
		return e
	}
	h.segments = ss
	h.seq = ss[len(ss)-1].Seq + 1
	h.frames = nil
	h.size = int64(journalHeaderSize)
	h.legacyActive = false
	h.saveCheckpoint()
	return nil
}
