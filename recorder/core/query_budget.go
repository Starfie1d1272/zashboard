package recorder

import (
	"context"
	"errors"
	"io"
)

var errJournalScanLimit = errors.New("journal query scan limit")

// Charges all actual frame reads, including canonical duplicate resolution,
// rather than just the selected window's index candidates.
type journalScanBudget struct {
	ctx    context.Context
	bytes  int64
	frames int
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
	if s.frames <= 0 || fm.size > s.bytes {
		return journalFrame{}, errJournalScanLimit
	}
	s.frames--
	s.bytes -= fm.size
	return readFrame(f, fm.offset, fm.size, id, false, func(r row) error {
		if e := s.check(); e != nil {
			return e
		}
		return visit(r)
	}, masks...)
}
