package recorder

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
)

const (
	compactFrameFlag uint32 = 1 << 31
	compactRawLimit         = 4 << 20
)

var errCompactPrefix = errors.New("compact journal row prefix differs from decoded kind")

// Recorder's own JSON row order is id, backendId, kind, then payload. A
// masked query can skip parsing the unrelated payloads in a verified sealed
// block. Only a literal canonical prefix is recognized; escapes, rearranged
// fields or other valid layouts fall back to ordinary JSON decoding. During
// sealing (and index rebuild) every recognized prefix is checked against the
// fully decoded kind, including legacy/custom rows with duplicate JSON keys.
func compactPrefixKind(line []byte) (uint16, bool) {
	for _, prefix := range []string{`{"id":"`, `","backendId":"`, `","kind":"`} {
		if !bytes.HasPrefix(line, []byte(prefix)) {
			return 0, false
		}
		line = line[len(prefix):]
		end := bytes.IndexByte(line, '"')
		if end < 0 || bytes.IndexByte(line[:end], '\\') >= 0 {
			return 0, false
		}
		if prefix == `","kind":"` {
			if end+1 >= len(line) || line[end+1] != ',' {
				return 0, false
			}
			return kindBit(string(line[:end])), true
		}
		line = line[end:]
	}
	return 0, false
}

// Zstandard is used only for sealed blocks, never for the durable poll
// append. A block retains the original row bytes, including unknown fields,
// numbers, physical order and duplicate revisions, without schema-specific
// reconstruction. Each block can be decoded independently.
func writeCompactFrame(w io.Writer, enc *zstd.Encoder, raw []byte) (int64, error) {
	if len(raw) == 0 || len(raw) > compactRawLimit {
		return 0, errors.New("invalid compact journal block size")
	}
	compressed := enc.EncodeAll(raw, nil)
	if len(compressed) == 0 || len(compressed) > compactRawLimit+65536 {
		return 0, errors.New("invalid compact journal encoded size")
	}
	var hdr [frameHeaderSize]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(len(compressed))|compactFrameFlag)
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(raw)))
	binary.BigEndian.PutUint32(hdr[8:12], crc32.ChecksumIEEE(hdr[:8]))
	if _, e := w.Write(hdr[:]); e != nil {
		return 0, e
	}
	n, e := w.Write(compressed)
	return int64(n + frameHeaderSize), e
}

func decodeCompactFrame(r io.Reader, compressed, raw int) ([]byte, error) {
	input := make([]byte, compressed)
	if _, e := io.ReadFull(r, input); e != nil {
		return nil, e
	}
	dec, e := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(compactRawLimit),
		zstd.WithDecoderMaxMemory(compactRawLimit), zstd.WithDecodeAllCapLimit(true))
	if e != nil {
		return nil, e
	}
	defer dec.Close()
	data, e := dec.DecodeAll(input, make([]byte, 0, raw))
	if e != nil {
		return nil, e
	}
	if len(data) != raw {
		return nil, errors.New("compact journal frame raw length mismatch")
	}
	return data, nil
}

// Compact one bounded active segment, before the existing seal rename. The
// source remains the authority until the candidate is synced and verified
// byte-for-byte in row order. If a crash follows replacement but precedes the
// seal, startup scans the compact active tail normally. Existing readers own
// an independent copy of that tail. Failed/small/non-beneficial compression
// leaves the ordinary append format intact.
func (h *history) compactActive() error {
	// Explicit legacy staging preserves the original physical ZRJ3 frames.
	if h.legacyActive || len(h.frames) < 2 || h.size < 64<<10 {
		return nil
	}
	if e := ensureScratch(filepath.Dir(h.path), h.size+compactRawLimit); e != nil {
		return nil
	}
	src, e := os.Open(h.path)
	if e != nil {
		return e
	}
	defer src.Close()
	dst, e := os.CreateTemp(filepath.Dir(h.path), ".recorder-compact-"+h.id+"-*")
	if e != nil {
		return nil // compression is optional under storage pressure
	}
	defer dst.Close()
	defer os.Remove(dst.Name())
	enc, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithWindowSize(compactRawLimit), zstd.WithEncoderCRC(true))
	if e != nil {
		return e
	}
	defer enc.Close()
	if _, e = dst.Write(append([]byte(compactJournalMagic), h.legacySHA[:]...)); e != nil {
		return nil
	}
	original := sha256.New()
	raw := make([]byte, 0, compactRawLimit)
	size := int64(journalHeaderSize)
	flush := func() error {
		if len(raw) == 0 {
			return nil
		}
		n, e := writeCompactFrame(dst, enc, raw)
		size += n
		raw = raw[:0]
		return e
	}
	for _, fm := range h.frames {
		_, data, e := readFrameRaw(src, fm.offset, fm.size)
		if e != nil {
			return e
		}
		original.Write(data)
		// Split on original newline boundaries only, retaining exact order.
		for len(data) > 0 {
			end := bytes.IndexByte(data, '\n')
			if end < 0 || end+1 > frameRawLimit {
				return errors.New("invalid row during segment compression")
			}
			end++
			if len(raw)+end > compactRawLimit {
				if e = flush(); e != nil {
					return nil
				}
			}
			raw = append(raw, data[:end]...)
			data = data[end:]
		}
	}
	if e = flush(); e != nil {
		return nil
	}
	// Do not replace the original for incompressible or near-equal candidates.
	if size >= h.size-h.size/20 {
		return nil
	}
	if e = dst.Sync(); e != nil {
		return nil
	}
	verified := sha256.New()
	var frames []journalFrame
	for off := int64(journalHeaderSize); off < size; {
		fm, data, e := readFrameRaw(dst, off, size-off)
		if e != nil {
			return e
		}
		verified.Write(data)
		fm, e = indexFrame(fm, data, h.id, true, nil)
		if errors.Is(e, errCompactPrefix) {
			return nil // unusual legacy JSON is retained in its original frames
		}
		if e != nil {
			return e
		}
		frames = append(frames, fm)
		off += fm.size
	}
	if !bytes.Equal(original.Sum(nil), verified.Sum(nil)) ||
		describeSegment(h.seq, size, h.legacyActive, frames).Count != describeSegment(h.seq, h.size, h.legacyActive, h.frames).Count {
		return errors.New("compact journal verification failed")
	}
	// Recheck the original source's identity and size before replacement.
	if st, e := src.Stat(); e != nil || st.Size() != h.size {
		return errors.New("active journal changed during compression")
	}
	if e = src.Close(); e != nil {
		return e
	}
	if e = dst.Close(); e != nil {
		return nil
	}
	published, e := publishJournal(dst.Name(), h.path)
	if published {
		h.frames, h.size = frames, size
	}
	return e
}
