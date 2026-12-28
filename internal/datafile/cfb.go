package datafile

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
)

// The Compound File Binary container ([MS-CFB]) of an Excel 97-2003
// workbook: a FAT file system in a file. Only one stream is read out of
// it. The whole file is already in memory and at most MaxBytes; a chain
// never visits a sector twice, so no header can make reading work or
// allocate more than the file's own size.

var cfbMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

const (
	cfbHeaderSize = 512
	cfbHeaderFATs = 109
	cfbEntrySize  = 128
	cfbMiniSector = 64
	// Streams below this size live in the mini stream.
	cfbMiniCutoff = 4096
	cfbEndOfChain = 0xFFFFFFFE
	cfbNoEntry    = 0xFFFFFFFF
	cfbStreamType = 2
	cfbRootType   = 5
)

type cfb struct {
	data []byte
	size int // of a sector
	n    int // sectors in the file, the last may be cut short
	fat  []uint32
}

func broken(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errBroken}, args...)...)
}

// cfbStream returns the stream of that name in the root storage, not one
// of an object embedded in another storage.
func cfbStream(data []byte, name string) ([]byte, error) {
	if len(data) < cfbHeaderSize || !bytes.HasPrefix(data, cfbMagic) {
		return nil, broken("no compound file header")
	}
	le := binary.LittleEndian
	major, order, shift := le.Uint16(data[26:]), le.Uint16(data[28:]), le.Uint16(data[30:])
	if order != 0xFFFE || le.Uint16(data[32:]) != 6 || !(major == 3 && shift == 9 || major == 4 && shift == 12) {
		return nil, broken("unknown compound file version")
	}
	c := &cfb{data: data, size: 1 << shift}
	if len(data) <= c.size {
		return nil, broken("no sectors")
	}
	c.n = (len(data) - 1) / c.size
	if err := c.loadFAT(); err != nil {
		return nil, err
	}

	chain, err := c.chain(le.Uint32(data[48:]))
	if err != nil {
		return nil, err
	}
	dir := c.join(chain)
	entries := uint32(len(dir) / cfbEntrySize)
	if entries == 0 || dir[66] != cfbRootType {
		return nil, broken("no root entry")
	}
	root := dir[:cfbEntrySize]

	// The root's entries form a binary tree under its child.
	seen := make([]bool, entries)
	next := []uint32{le.Uint32(root[76:])}
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if id == cfbNoEntry {
			continue
		}
		if id >= entries || seen[id] {
			return nil, broken("bad directory tree")
		}
		seen[id] = true
		e := dir[int(id)*cfbEntrySize:][:cfbEntrySize]
		if e[66] == cfbStreamType && strings.EqualFold(cfbName(e), name) {
			return c.stream(root, e)
		}
		next = append(next, le.Uint32(e[68:]), le.Uint32(e[72:]))
	}
	return nil, broken("no stream %q", name)
}

// cfbName is a directory entry's name: UTF-16 with a closing NUL, both
// counted in its length.
func cfbName(e []byte) string {
	n := int(binary.LittleEndian.Uint16(e[64:]))
	if n < 2 || n > 64 || n%2 != 0 {
		return ""
	}
	units := make([]uint16, n/2-1)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(e[2*i:])
	}
	return string(utf16.Decode(units))
}

// sector is sector id's bytes, fewer than a sector's when the file ends
// within it.
func (c *cfb) sector(id uint32) ([]byte, bool) {
	if int64(id) >= int64(c.n) {
		return nil, false
	}
	start := (int(id) + 1) * c.size
	return c.data[start:min(start+c.size, len(c.data))], true
}

// loadFAT reads the allocation table from the sectors the header lists and
// those its DIFAT chain adds.
func (c *cfb) loadFAT() error {
	le := binary.LittleEndian
	count := le.Uint32(c.data[44:])
	if count == 0 || int64(count) > int64(c.n) {
		return broken("%d allocation table sectors", count)
	}
	ids := make([]uint32, 0, count)
	for i := 0; i < cfbHeaderFATs && len(ids) < int(count); i++ {
		ids = append(ids, le.Uint32(c.data[76+4*i:]))
	}
	seen := make([]bool, c.n)
	for at := le.Uint32(c.data[68:]); len(ids) < int(count); {
		sec, ok := c.sector(at)
		if !ok || len(sec) != c.size || seen[at] {
			return broken("bad DIFAT chain")
		}
		seen[at] = true
		for i := 0; i < c.size/4-1 && len(ids) < int(count); i++ {
			ids = append(ids, le.Uint32(sec[4*i:]))
		}
		at = le.Uint32(sec[c.size-4:])
	}
	used := make([]bool, c.n)
	for _, id := range ids {
		sec, ok := c.sector(id)
		if !ok || used[id] {
			return broken("bad allocation table sector")
		}
		used[id] = true
		for i := 0; i+4 <= len(sec); i += 4 {
			c.fat = append(c.fat, le.Uint32(sec[i:]))
		}
	}
	return nil
}

// follow is the chain from start through table, whose first limit
// entries exist.
func follow(table []uint32, start uint32, limit int) ([]uint32, error) {
	limit = min(limit, len(table))
	seen := make([]bool, limit)
	var out []uint32
	for at := start; at != cfbEndOfChain; at = table[at] {
		if int64(at) >= int64(limit) || seen[at] {
			return nil, broken("bad sector chain")
		}
		seen[at] = true
		out = append(out, at)
	}
	return out, nil
}

func (c *cfb) chain(start uint32) ([]uint32, error) { return follow(c.fat, start, c.n) }

// join is the bytes of a chain's sectors.
func (c *cfb) join(chain []uint32) []byte {
	var out []byte
	for _, id := range chain {
		sec, _ := c.sector(id)
		out = append(out, sec...)
	}
	return out
}

// stream reads the stream of directory entry e: from the mini stream,
// which is the root entry's, when it is small.
func (c *cfb) stream(root, e []byte) ([]byte, error) {
	start, size, err := c.extent(e)
	if err != nil {
		return nil, err
	}
	if size >= cfbMiniCutoff {
		chain, err := c.chain(start)
		if err != nil {
			return nil, err
		}
		return cut(c.join(chain), size)
	}
	rootStart, rootSize, err := c.extent(root)
	if err != nil {
		return nil, err
	}
	chain, err := c.chain(rootStart)
	if err != nil {
		return nil, err
	}
	mini, err := cut(c.join(chain), rootSize)
	if err != nil {
		return nil, err
	}
	if chain, err = c.chain(binary.LittleEndian.Uint32(c.data[60:])); err != nil {
		return nil, err
	}
	raw := c.join(chain)
	table := make([]uint32, len(raw)/4)
	for i := range table {
		table[i] = binary.LittleEndian.Uint32(raw[4*i:])
	}
	ids, err := follow(table, start, (len(mini)+cfbMiniSector-1)/cfbMiniSector)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, id := range ids {
		at := int(id) * cfbMiniSector
		out = append(out, mini[at:min(at+cfbMiniSector, len(mini))]...)
	}
	return cut(out, size)
}

// extent is where an entry's stream starts and how long it is. A version 3
// file only defines the low half of the size.
func (c *cfb) extent(e []byte) (start uint32, size int, err error) {
	le := binary.LittleEndian
	n := le.Uint64(e[120:])
	if c.size == 512 {
		n &= 0xFFFFFFFF
	}
	if n > uint64(len(c.data)) {
		return 0, 0, broken("stream larger than its file")
	}
	return le.Uint32(e[116:]), int(n), nil
}

func cut(data []byte, size int) ([]byte, error) {
	if len(data) < size {
		return nil, broken("stream cut short")
	}
	return data[:size], nil
}
