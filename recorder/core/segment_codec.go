package recorder

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
)

const (
	compactFrameFlag      = uint32(1 << 31)
	compactRawLimit       = 4 << 20
	compactLaneHeaderSize = 16
	// One bit per row, plus the bounded Zstd frame overhead.
	compactLaneOverhead = compactRawLimit/8 + 65536
)

type laneSelection uint8

const (
	laneAll laneSelection = iota
	laneConnections
	laneOther
)

func selectLane(masks []uint16) laneSelection {
	if len(masks) == 0 || masks[0] == 0 {
		return laneAll
	}
	connection := kindBit("connection")
	if masks[0] == connection {
		return laneConnections
	}
	if masks[0]&connection == 0 {
		return laneOther
	}
	return laneAll
}

type framePayload struct {
	raw, order []byte
	count      int
	selection  laneSelection
}

func connectionAt(order []byte, i int) bool {
	return order[i/8]&(1<<uint(i%8)) != 0
}

func takeRow(data []byte) ([]byte, []byte, error) {
	end := bytes.IndexByte(data, '\n')
	if end < 0 || end+1 > frameRawLimit {
		return nil, nil, errors.New("incomplete or oversized journal row")
	}
	return data[:end+1], data[end+1:], nil
}

// Seal two independent standard Zstandard streams of opaque JSON rows. A
// checksummed bit per original row records its lane, so full export restores
// the exact byte order and selective queries retain original ordinals. No
// data fields are reconstructed, normalized, or truncated.
func writeCompactFrame(w io.Writer, enc *zstd.Encoder, raw []byte) (int64, error) {
	if len(raw) == 0 || len(raw) > compactRawLimit {
		return 0, errors.New("invalid compact journal block size")
	}
	var order []byte
	count, connRaw := 0, 0
	for data := raw; len(data) > 0; {
		line, rest, e := takeRow(data)
		if e != nil {
			return 0, e
		}
		var header struct {
			Kind string `json:"kind"`
		}
		if e = json.Unmarshal(line, &header); e != nil {
			return 0, e
		}
		if count%8 == 0 {
			order = append(order, 0)
		}
		if header.Kind == "connection" {
			order[count/8] |= 1 << uint(count%8)
			connRaw += len(line)
		}
		count++
		data = rest
	}
	// One bounded allocation for both lanes avoids growth copies and
	// retains the original row order within each lane.
	lanesRaw := make([]byte, len(raw))
	co, oo := 0, connRaw
	data := raw
	for i := 0; i < count; i++ {
		line, rest, e := takeRow(data)
		if e != nil {
			return 0, e
		}
		if connectionAt(order, i) {
			co += copy(lanesRaw[co:connRaw], line)
		} else {
			oo += copy(lanesRaw[oo:], line)
		}
		data = rest
	}
	encode := func(data []byte) []byte {
		if len(data) == 0 {
			return nil
		}
		return enc.EncodeAll(data, nil)
	}
	cz, oz := encode(lanesRaw[:connRaw]), encode(lanesRaw[connRaw:])
	var lanes [compactLaneHeaderSize]byte
	binary.BigEndian.PutUint32(lanes[:4], uint32(count))
	binary.BigEndian.PutUint32(lanes[4:8], uint32(connRaw))
	binary.BigEndian.PutUint32(lanes[8:12], uint32(len(cz)))
	binary.BigEndian.PutUint32(lanes[12:16], crc32.Update(crc32.ChecksumIEEE(lanes[:12]), crc32.IEEETable, order))
	n := len(lanes) + len(order) + len(cz) + len(oz)
	if n > compactRawLimit+compactLaneOverhead {
		return 0, errors.New("invalid compact journal encoded size")
	}
	var hdr [frameHeaderSize]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(n)|compactFrameFlag)
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(raw)))
	binary.BigEndian.PutUint32(hdr[8:12], crc32.ChecksumIEEE(hdr[:8]))
	for _, p := range [][]byte{hdr[:], lanes[:], order, cz, oz} {
		if written, e := w.Write(p); e != nil {
			return 0, e
		} else if written != len(p) {
			return 0, io.ErrShortWrite
		}
	}
	return int64(frameHeaderSize + n), nil
}

func decodeLane(r io.ReaderAt, offset int64, compressed, raw int) ([]byte, error) {
	if raw == 0 && compressed == 0 {
		return nil, nil
	}
	if raw <= 0 || compressed <= 0 {
		return nil, errors.New("invalid compact journal lane size")
	}
	input := make([]byte, compressed)
	if _, e := r.ReadAt(input, offset); e != nil {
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
		return nil, errors.New("compact journal lane raw length mismatch")
	}
	return data, nil
}

func readCompactFrame(r io.ReaderAt, f *journalFrame, compressed, raw int, selection laneSelection) (framePayload, error) {
	var header [compactLaneHeaderSize]byte
	if compressed < len(header) {
		return framePayload{}, errors.New("invalid compact journal lane header")
	}
	if _, e := r.ReadAt(header[:], 0); e != nil {
		return framePayload{}, e
	}
	count := int(binary.BigEndian.Uint32(header[:4]))
	cr := int(binary.BigEndian.Uint32(header[4:8]))
	cn := int(binary.BigEndian.Uint32(header[8:12]))
	if count <= 0 || count > raw/2 || cr < 0 || cr > raw || cn < 0 {
		return framePayload{}, errors.New("invalid compact journal lane metadata")
	}
	orderLen := (count + 7) / 8
	base := len(header) + orderLen
	on, oraw := compressed-base-cn, raw-cr
	if base > compressed || cn > compressed-base || (cr == 0) != (cn == 0) || (oraw == 0) != (on == 0) {
		return framePayload{}, errors.New("invalid compact journal lane boundaries")
	}
	order := make([]byte, orderLen)
	if _, e := r.ReadAt(order, int64(len(header))); e != nil {
		return framePayload{}, e
	}
	if binary.BigEndian.Uint32(header[12:]) != crc32.Update(crc32.ChecksumIEEE(header[:12]), crc32.IEEETable, order) {
		return framePayload{}, errors.New("compact journal order checksum mismatch")
	}
	f.connectionBytes = int64(frameHeaderSize + base + cn)
	f.otherBytes = int64(frameHeaderSize + base + on)
	var conn, other []byte
	var e error
	if selection != laneOther {
		conn, e = decodeLane(r, int64(base), cn, cr)
		if e != nil {
			return framePayload{}, e
		}
	}
	if selection != laneConnections {
		other, e = decodeLane(r, int64(base+cn), on, oraw)
		if e != nil {
			return framePayload{}, e
		}
	}
	if selection == laneConnections {
		return framePayload{conn, order, count, selection}, nil
	}
	if selection == laneOther {
		return framePayload{other, order, count, selection}, nil
	}
	data := make([]byte, 0, raw)
	for i := 0; i < count; i++ {
		lane := &other
		if connectionAt(order, i) {
			lane = &conn
		}
		line, rest, e := takeRow(*lane)
		if e != nil {
			return framePayload{}, e
		}
		*lane = rest
		data = append(data, line...)
	}
	if len(conn) != 0 || len(other) != 0 || len(data) != raw {
		return framePayload{}, errors.New("compact journal order or raw size mismatch")
	}
	return framePayload{raw: data, order: order, count: count}, nil
}

func visitCompactLane(f journalFrame, p framePayload, id string, visit func(row) error) (journalFrame, error) {
	for i := 0; i < p.count; i++ {
		connection := connectionAt(p.order, i)
		if connection != (p.selection == laneConnections) {
			continue
		}
		line, rest, e := takeRow(p.raw)
		if e != nil {
			return f, e
		}
		p.raw = rest
		v, e := parseRow(line, id)
		if e != nil || (v.Kind == "connection") != connection {
			return f, errors.New("compact journal row differs from lane")
		}
		v.frameOffset, v.ordinal = f.offset, i
		f.observe(v)
		if visit != nil {
			if e = visit(v); e != nil {
				return f, e
			}
		}
	}
	if len(p.raw) != 0 {
		return f, errors.New("compact journal lane count mismatch")
	}
	return f, nil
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
	if e := ensureScratch(filepath.Dir(h.path), h.size+compactRawLimit+compactLaneOverhead); e != nil {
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
		fm, payload, e := readFrameContent(dst, off, size-off, laneAll)
		if e != nil {
			return e
		}
		verified.Write(payload.raw)
		fm, e = indexFrame(fm, payload, h.id, true, nil)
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
