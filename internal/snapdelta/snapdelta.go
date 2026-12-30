// Package snapdelta writes a file as its difference from an older one, for
// files like database snapshots whose content mostly stays but moves around.
//
// The new file is cut into pieces. Each is compressed by zstd with the part of
// the old file it came from as the dictionary, so what is unchanged costs next
// to nothing. The caller checks the hash of the result.
package snapdelta

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"slices"

	"github.com/klauspost/compress/zstd"
)

const (
	magic     = "DSD1"
	blockSize = 4096      // finds where content moved; a database page
	pieceSize = 1 << 20   // the encoder indexes about this much well
	margin    = 128 << 10 // of the old file on both sides of a piece
	maxPacked = 2 * pieceSize
	dictID    = 1
)

// ErrCorrupt is a difference that does not fit the old file or is damaged.
var ErrCorrupt = errors.New("snapshot difference is corrupt")

type pieceHeader struct {
	DictAt                   int64
	DictSize, Size, PackSize uint32 // all 0 at the end
}

// Write writes to w how to get cur from old.
func Write(w io.Writer, old, cur io.ReaderAt, oldSize, curSize int64) error {
	from, err := findPieces(old, cur, oldSize, curSize)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, magic); err != nil {
		return err
	}
	for i, start := range from {
		at := int64(i) * pieceSize
		piece, err := readRange(cur, at, min(at+pieceSize, curSize))
		if err != nil {
			return err
		}
		h := pieceHeader{DictAt: min(max(start-margin, 0), oldSize), Size: uint32(len(piece))}
		dict, err := readRange(old, h.DictAt, max(min(start+pieceSize+margin, oldSize), h.DictAt))
		if err != nil {
			return err
		}
		h.DictSize = uint32(len(dict))
		opts := []zstd.EOption{zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(2 * pieceSize)}
		if len(dict) > 0 {
			opts = append(opts, zstd.WithEncoderDictRaw(dictID, dict))
		}
		enc, err := zstd.NewWriter(nil, opts...)
		if err != nil {
			return err
		}
		packed := enc.EncodeAll(piece, nil)
		h.PackSize = uint32(len(packed))
		if err := errors.Join(enc.Close(), binary.Write(w, binary.BigEndian, h)); err != nil {
			return err
		}
		if _, err := w.Write(packed); err != nil {
			return err
		}
	}
	return binary.Write(w, binary.BigEndian, pieceHeader{})
}

func readRange(f io.ReaderAt, from, to int64) ([]byte, error) {
	b := make([]byte, to-from)
	_, err := io.ReadFull(io.NewSectionReader(f, from, to-from), b)
	return b, err
}

// A wrong match only makes a piece compress badly.
var seed = maphash.MakeSeed()

// findPieces says for each piece of cur where in old most of its blocks were.
func findPieces(old, cur io.ReaderAt, oldSize, curSize int64) ([]int64, error) {
	const twice = -1 // says nothing about the place
	where := map[uint64]int64{}
	err := eachBlock(old, oldSize, func(at int64, sum uint64) {
		if _, ok := where[sum]; ok {
			at = twice
		}
		where[sum] = at
	})
	if err != nil {
		return nil, err
	}
	moves := make([][]int64, (curSize+pieceSize-1)/pieceSize)
	err = eachBlock(cur, curSize, func(at int64, sum uint64) {
		if was, ok := where[sum]; ok && was != twice {
			moves[at/pieceSize] = append(moves[at/pieceSize], was-at)
		}
	})
	from := make([]int64, len(moves))
	move := int64(0) // of the piece before, if a piece has no block of its own
	for i, m := range moves {
		if len(m) > 0 {
			slices.Sort(m)
			move = m[len(m)/2]
		}
		from[i] = int64(i)*pieceSize + move
	}
	return from, err
}

func eachBlock(f io.ReaderAt, size int64, do func(at int64, sum uint64)) error {
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, size), 1<<20)
	b := make([]byte, blockSize)
	for at := int64(0); at+blockSize <= size; at += blockSize {
		if _, err := io.ReadFull(r, b); err != nil {
			return err
		}
		do(at, maphash.Bytes(seed, b))
	}
	return nil
}

// NewReader reads the new file from what Write wrote. An error of r is passed
// on as it is, a difference that breaks off is io.ErrUnexpectedEOF, and one
// that does not fit is ErrCorrupt.
func NewReader(r io.Reader, old io.ReaderAt) io.Reader {
	return &reader{r: r, old: old}
}

type reader struct {
	r     io.Reader
	old   io.ReaderAt
	begun bool
	left  bytes.Reader // of the piece
	err   error
}

func (d *reader) Read(p []byte) (int, error) {
	for d.left.Len() == 0 && d.err == nil {
		d.err = d.next()
	}
	if d.left.Len() == 0 {
		return 0, d.err
	}
	return d.left.Read(p)
}

func (d *reader) next() error {
	if !d.begun {
		var b [len(magic)]byte
		if _, err := io.ReadFull(d.r, b[:]); err != nil {
			return broken(err)
		}
		if string(b[:]) != magic {
			return fmt.Errorf("%w: unknown format", ErrCorrupt)
		}
		d.begun = true
	}
	var h pieceHeader
	if err := binary.Read(d.r, binary.BigEndian, &h); err != nil {
		return broken(err)
	}
	if h == (pieceHeader{}) {
		return io.EOF
	}
	if h.Size == 0 || h.Size > pieceSize || h.PackSize > maxPacked || h.DictSize > pieceSize+2*margin || h.DictAt < 0 {
		return fmt.Errorf("%w: impossible sizes", ErrCorrupt)
	}
	packed := make([]byte, h.PackSize)
	if _, err := io.ReadFull(d.r, packed); err != nil {
		return broken(err)
	}
	opts := []zstd.DOption{zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(pieceSize)}
	if h.DictSize > 0 {
		dict, err := readRange(d.old, h.DictAt, h.DictAt+int64(h.DictSize))
		if err != nil {
			return fmt.Errorf("%w: old file: %v", ErrCorrupt, err)
		}
		opts = append(opts, zstd.WithDecoderDictRaw(dictID, dict))
	}
	dec, err := zstd.NewReader(nil, opts...)
	if err != nil {
		return err
	}
	defer dec.Close()
	piece, err := dec.DecodeAll(packed, make([]byte, 0, h.Size))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if len(piece) != int(h.Size) {
		return fmt.Errorf("%w: wrong size", ErrCorrupt)
	}
	d.left.Reset(piece)
	return nil
}

func broken(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
