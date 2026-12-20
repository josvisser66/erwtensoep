package fs

import (
	"bufio"
	"cmp"
	"container/heap"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"slices"

	"josvisser.nl/erwtensoep/internal/storage"
)

// Small inventories stay in memory. Larger inputs share one private
// scratch file per side, with a sorted run for each chunk of fingerprints.
const compareRunBytes = 3 << 20

type compareRecord struct {
	name string
	archiveFingerprint
}

type compareIndex struct {
	ctx         context.Context
	limit, used int
	rows        []compareRecord
	file        *os.File
	runs        []compareRun
	targets     map[string]bool
	links       map[string]archiveFingerprint
}

type compareRun struct {
	offset, length int64
	count          int
}

func (idx *compareIndex) close() {
	if idx.file != nil {
		idx.file.Close()
	}
}

func (idx *compareIndex) add(name string, fp archiveFingerprint) error {
	if fp.kind == storage.ArchiveHardlink {
		if idx.targets == nil {
			idx.targets = make(map[string]bool)
		}
		idx.targets[name], idx.targets[fp.link] = true, true
	}
	// Reserve the rest of the first run only once an inventory is large
	// enough to benefit. Reuse its backing array for all subsequent runs.
	if len(idx.rows) == 2048 && idx.file == nil {
		capacity := idx.limit / (idx.used / len(idx.rows))
		if capacity > cap(idx.rows) {
			rows := make([]compareRecord, len(idx.rows), capacity)
			copy(rows, idx.rows)
			idx.rows = rows
		}
	}
	idx.rows = append(idx.rows, compareRecord{name, fp})
	idx.used += 88 + len(name) + len(fp.link)
	if idx.used >= idx.limit {
		return idx.spill()
	}
	return nil
}

// Stable ties preserve the first physical member for duplicate paths.
func (idx *compareIndex) sort() {
	slices.SortStableFunc(idx.rows, func(a, b compareRecord) int { return cmp.Compare(a.name, b.name) })
}

func (idx *compareIndex) spill() error {
	if idx.file == nil {
		file, err := os.CreateTemp("", ".erwtensoep-compare-*")
		if err != nil {
			return fmt.Errorf("create comparison scratch file: %w", err)
		}
		idx.file = file
		// On Unix an open file remains usable after unlink. It cannot appear
		// in a later directory scan or survive interruption of this process.
		if err := os.Remove(file.Name()); err != nil {
			return err
		}
	}
	idx.sort()
	start, err := idx.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(idx.file, 64<<10)
	var header [recordHeaderSize]byte
	for i := range idx.rows {
		if err := idx.ctx.Err(); err != nil {
			return err
		}
		if err := idx.rows[i].write(w, header[:]); err != nil {
			return fmt.Errorf("write comparison scratch file: %w", err)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	end, err := idx.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	idx.runs = append(idx.runs, compareRun{start, end - start, len(idx.rows)})
	clear(idx.rows)
	idx.rows = idx.rows[:0]
	idx.used = 0
	return nil
}

// A length-prefixed binary record preserves arbitrary Unix path bytes,
// including embedded newlines and invalid UTF-8. No file payload is stored.
const recordHeaderSize = 1 + 8 + 4 + 4 + 32

func (r *compareRecord) write(w *bufio.Writer, buf []byte) error {
	if uint64(len(r.name)) > math.MaxUint32 || uint64(len(r.link)) > math.MaxUint32 {
		return fmt.Errorf("path too long to compare")
	}
	buf[0] = byte(r.kind)
	binary.LittleEndian.PutUint64(buf[1:], uint64(r.size))
	binary.LittleEndian.PutUint32(buf[9:], uint32(len(r.name)))
	binary.LittleEndian.PutUint32(buf[13:], uint32(len(r.link)))
	copy(buf[17:], r.sum[:])
	w.Write(buf[:])
	w.WriteString(r.name)
	_, err := w.WriteString(r.link)
	return err
}

type runReader struct {
	input       *bufio.Reader
	order, left int
	remaining   int64
	row         compareRecord
	scratch     []byte
	header      [recordHeaderSize]byte
}

func (r *runReader) advance() error {
	buf := r.header[:]
	if _, err := io.ReadFull(r.input, buf); err != nil {
		return err
	}
	a := int64(binary.LittleEndian.Uint32(buf[9:]))
	b := int64(binary.LittleEndian.Uint32(buf[13:]))
	// Reject impossible lengths before allocating a buffer for the record.
	r.remaining -= recordHeaderSize + a + b
	if r.remaining < 0 || a+b > math.MaxInt {
		return io.ErrUnexpectedEOF
	}
	n := int(a + b)
	r.scratch = slices.Grow(r.scratch[:0], n)[:n]
	if _, err := io.ReadFull(r.input, r.scratch); err != nil {
		return err
	}
	r.row.name = string(r.scratch[:a])
	r.row.link = string(r.scratch[a:])
	r.row.size = int64(binary.LittleEndian.Uint64(buf[1:]))
	r.row.kind = storage.ArchiveObjectType(buf[0])
	copy(r.row.sum[:], buf[17:])
	r.left--
	return nil
}

type compareHeap []*runReader

func (h compareHeap) Len() int { return len(h) }
func (h compareHeap) Less(i, j int) bool {
	if h[i].row.name == h[j].row.name {
		return h[i].order < h[j].order
	}
	return h[i].row.name < h[j].row.name
}
func (h compareHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *compareHeap) Push(x any)   { *h = append(*h, x.(*runReader)) }
func (h *compareHeap) Pop() any {
	i := len(*h) - 1
	item := (*h)[i]
	(*h)[i] = nil
	*h = (*h)[:i]
	return item
}

type compareCursor struct {
	index     *compareIndex
	heap      compareHeap
	rows      []compareRecord
	prev      string
	started   bool
	duplicate func(string) error
}

func (idx *compareIndex) cursor(duplicate func(string) error) (*compareCursor, error) {
	c := &compareCursor{index: idx, rows: idx.rows, duplicate: duplicate}
	for i, run := range idx.runs {
		section := io.NewSectionReader(idx.file, run.offset, run.length)
		r := &runReader{input: bufio.NewReader(section), order: i, left: run.count, remaining: run.length}
		if err := r.advance(); err != nil {
			return nil, err
		}
		c.heap = append(c.heap, r)
	}
	heap.Init(&c.heap)
	return c, nil
}

func (c *compareCursor) next() (compareRecord, bool, error) {
	for {
		var row compareRecord
		if err := c.index.ctx.Err(); err != nil {
			return row, false, err
		}
		switch {
		case len(c.rows) > 0:
			row = c.rows[0]
			c.rows = c.rows[1:]
		case len(c.heap) > 0:
			r := c.heap[0]
			row = r.row
			if r.left == 0 {
				heap.Pop(&c.heap)
			} else {
				if err := r.advance(); err != nil {
					return row, false, err
				}
				heap.Fix(&c.heap, 0)
			}
		default:
			return row, false, nil
		}
		if c.started && c.prev == row.name {
			if c.duplicate != nil {
				if err := c.duplicate(row.name); err != nil {
					return row, false, err
				}
			}
			continue
		}
		c.prev, c.started = row.name, true
		if row.kind == storage.ArchiveHardlink && c.index.links != nil {
			row.archiveFingerprint = c.index.links[row.name]
		}
		return row, true, nil
	}
}

// Report invalid members before ordinary differences. Hard links can
// point forward or through other aliases, so collect their targets during
// this metadata pass. The underlying archives are still read only once.
func (idx *compareIndex) finish(duplicate func(string) error) error {
	if idx.file == nil {
		idx.sort()
	} else {
		if len(idx.rows) > 0 {
			if err := idx.spill(); err != nil {
				return err
			}
		}
		idx.rows = nil
	}
	c, err := idx.cursor(duplicate)
	if err != nil {
		return err
	}
	links := make(map[string]archiveFingerprint)
	for {
		row, ok, err := c.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		if idx.targets[row.name] {
			links[row.name] = row.archiveFingerprint
		}
	}
	idx.targets = nil
	if err := resolveCompareLinks(idx.ctx, links); err != nil {
		return err
	}
	idx.links = links
	return nil
}
