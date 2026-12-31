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
	physical := fm.size
	switch selectLane(masks) {
	case laneConnections:
		if fm.connectionBytes > 0 {
			physical = fm.connectionBytes
		}
	case laneOther:
		if fm.otherBytes > 0 {
			physical = fm.otherBytes
		}
	}
	if s.frames <= 0 || physical > s.bytes {
		return journalFrame{}, errJournalScanLimit
	}
	s.frames--
	s.bytes -= physical
	result, e := readFrame(f, fm.offset, fm.size, id, false, func(r row) error {
		if e := s.check(); e != nil {
			return e
		}
		return visit(r)
	}, masks...)
	if e == nil && fm.compact && (result.connectionBytes != fm.connectionBytes || result.otherBytes != fm.otherBytes) {
		return result, errors.New("compact journal lane index mismatch")
	}
	return result, e
}
