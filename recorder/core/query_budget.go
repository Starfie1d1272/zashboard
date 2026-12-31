package recorder

import (
	"bytes"
	"context"
	"errors"
	"io"
)

var errJournalScanLimit = errors.New("journal query scan limit")

// Charges all actual frame reads, including canonical duplicate resolution,
// rather than just the selected window's index candidates.
type journalScanBudget struct {
	ctx        context.Context
	bytes      int64
	frames     int
	cacheLimit int64
	cacheBytes int64
	cachePeak  int64
	cacheHits  int
	cache      []cachedJournalBlock
}

type cachedJournalBlock struct {
	offset int64
	data   []byte
}

// Logical offsets remain absolute even when a compressed block is served
// from memory, so equal-time revision ordering is unchanged.
func (b cachedJournalBlock) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(b.data).ReadAt(p, off-b.offset)
}

func (s *journalScanBudget) check() error {
	if s == nil {
		return nil
	}
	return s.ctx.Err()
}
func (s *journalScanBudget) readFrame(f io.ReaderAt, fm journalFrame, id string, visit func(row) error, masks ...uint16) (journalFrame, error) {
	if s == nil {
		return readFrame(f, fm.offset, fm.size, id, false, visit, masks...)
	}
	if e := s.check(); e != nil {
		return journalFrame{}, e
	}
	read := func(r io.ReaderAt) (journalFrame, error) {
		return readFrame(r, fm.offset, fm.size, id, false, func(r row) error {
			if e := s.check(); e != nil {
				return e
			}
			return visit(r)
		}, masks...)
	}
	// Overview visits health windows in bounded slabs. Nearby slabs may
	// select the same compact block; charge actual physical reads, not
	// repeated uses of a genuinely cached block. Keep only a small bounded
	// compressed-byte LRU, never a history-sized decompressed working set.
	if fm.compact && s.cacheLimit > 0 {
		for i := len(s.cache) - 1; i >= 0; i-- {
			b := s.cache[i]
			if b.offset == fm.offset && int64(len(b.data)) == fm.size {
				copy(s.cache[i:], s.cache[i+1:])
				s.cache[len(s.cache)-1] = b
				s.cacheHits++
				return read(b)
			}
		}
	}
	if s.frames <= 0 || fm.size > s.bytes {
		return journalFrame{}, errJournalScanLimit
	}
	s.frames--
	s.bytes -= fm.size
	if fm.compact && fm.size <= s.cacheLimit {
		for len(s.cache) > 0 && (s.cacheBytes+fm.size > s.cacheLimit || len(s.cache) >= 64) {
			s.cacheBytes -= int64(len(s.cache[0].data))
			s.cache[0] = cachedJournalBlock{}
			s.cache = s.cache[1:]
		}
		b := cachedJournalBlock{offset: fm.offset, data: make([]byte, fm.size)}
		if _, e := f.ReadAt(b.data, fm.offset); e != nil {
			return journalFrame{}, e
		}
		s.cache = append(s.cache, b)
		s.cacheBytes += fm.size
		s.cachePeak = max(s.cachePeak, s.cacheBytes)
		return read(b)
	}
	return read(f)
}
