package lab

import (
	"bytes"
	"errors"
	"hash/crc32"
	"math/bits"

	"pennylog/internal/b91"
	"pennylog/internal/rc"
)

// lz is LZ77 plus LZMA-style adaptive models on the range coder, with the
// models snapshotted at freeze. It is a reference point for the rounds.
type lz struct {
	limit  int
	hist   []byte
	head   []int32
	prev   []int32
	p, sv  lzModels
	frozen bool
	i, d   int
	c      rc.Coder
}

type lzModels struct {
	match [12]uint16
	rep   [12]uint16
	rep0  [12]uint16
	repN  [2]uint16
	lit   [16][768]uint16
	len   [2][1 + 1 + 8 + 8 + 256]uint16
	slot  [4][64]uint16
	low   [16]uint16
	reps  [4]int
	state int
}

const lzHash = 15

func newLZ(limit int) *lz {
	l := &lz{limit: limit, head: make([]int32, 1<<lzHash)}
	fill := func(s []uint16) {
		for i := range s {
			s[i] = 1 << 15
		}
	}
	fill(l.p.match[:])
	fill(l.p.rep[:])
	fill(l.p.rep0[:])
	fill(l.p.repN[:])
	for i := range l.p.lit {
		fill(l.p.lit[i][:])
	}
	for i := range l.p.len {
		fill(l.p.len[i][:])
	}
	for i := range l.p.slot {
		fill(l.p.slot[i][:])
	}
	fill(l.p.low[:])
	l.p.reps = [4]int{1, 1, 1, 1}
	return l
}

func (l *lz) bit(b int, p *uint16) int {
	b = l.c.Bit(b, min(max(uint32(*p), 64), 65535-64))
	if b != 0 {
		*p += (65535 - *p) >> 4
	} else {
		*p -= *p >> 4
	}
	return b
}

func (l *lz) tree(v, n int, p []uint16) int {
	m := 1
	for i := n - 1; i >= 0; i-- {
		m = m<<1 | l.bit(v>>uint(i)&1, &p[m])
	}
	return m - 1<<uint(n)
}

func (l *lz) length(v int, s int) int { // v >= 2, up to 273
	p := &l.p.len[s]
	v -= 2
	if l.bit(b2i(v >= 8), &p[0]) == 0 {
		return 2 + l.tree(v, 3, p[2:10])
	}
	if l.bit(b2i(v >= 16), &p[1]) == 0 {
		return 10 + l.tree(v-8, 3, p[10:18])
	}
	return 18 + l.tree(v-16, 8, p[18:])
}

func (l *lz) dist(d, ln int) int { // d >= 1
	d--
	n := bits.Len(uint(d))
	sl := n
	if n > 1 {
		sl = n<<1 | d>>(uint(n)-2)&1
	}
	sl = l.tree(sl, 6, l.p.slot[min(ln-2, 3)][:])
	if sl < 2 {
		return sl + 1
	}
	n = sl >> 1
	v := 2 | sl&1
	for i := n - 3; i >= 0; i-- {
		if i < 4 {
			v = v<<1 | l.bit(d>>uint(i)&1, &l.p.low[i])
		} else {
			v = v<<1 | l.c.Bit(d>>uint(i)&1, 1<<15)
		}
	}
	return v + 1
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (l *lz) hash(i int) uint32 {
	v := uint32(l.hist[i]) | uint32(l.hist[i+1])<<8 | uint32(l.hist[i+2])<<16
	return v * 0x9e3779b1 >> (32 - lzHash)
}

func (l *lz) insert(i int) {
	for len(l.prev) <= i {
		l.prev = append(l.prev, 0)
	}
	if i+2 < len(l.hist) {
		h := l.hash(i)
		l.prev[i] = l.head[h]
		l.head[h] = int32(i + 1)
	}
}

func (l *lz) uninsert(from, to int) {
	for i := to - 1; i >= from; i-- {
		if i+2 < len(l.hist) {
			l.head[l.hash(i)] = l.prev[i]
		}
	}
}

func (l *lz) mlen(i, j, end int) int {
	n := 0
	for i+n < end && n < 273 && l.hist[i+n] == l.hist[j+n] {
		n++
	}
	return n
}

func (l *lz) find(i, end int) (ln, dist, rep int) {
	rep = -1
	for r, d := range l.p.reps {
		if d <= i {
			if n := l.mlen(i, i-d, end); n >= 2 && n > ln {
				ln, dist, rep = n, d, r
			}
		}
	}
	if i+2 >= end {
		return
	}
	for j, k := l.head[l.hash(i)], 0; j > 0 && k < 64; j, k = l.prev[j-1], k+1 {
		n := l.mlen(i, int(j-1), end)
		d := i - int(j-1)
		need := ln + 1
		if rep >= 0 {
			need = ln + 2
		}
		if n >= need && (n > 3 || d < 4096) && n >= 3 {
			ln, dist, rep = n, d, -1
		}
	}
	return
}

func (l *lz) literal(sym int, i int) int {
	prev, mb := byte('\n'), 0
	if i > 0 {
		prev = l.hist[i-1]
	}
	p := &l.p.lit[prev>>4]
	m := 1
	if l.p.state != 0 && l.p.reps[0] <= i {
		mb = int(l.hist[i-l.p.reps[0]])
		for b := 7; b >= 0; b-- {
			e := mb >> uint(b) & 1
			x := l.bit(sym>>uint(b)&1, &p[256*(1+e)+m])
			m = m<<1 | x
			if x != e {
				break
			}
		}
	}
	for m < 256 {
		b := 7 - (bits.Len(uint(m)) - 1)
		m = m<<1 | l.bit(sym>>uint(b)&1, &p[m])
	}
	return m & 255
}

// run codes raw (encoding) or appends n bytes to hist (decoding).
func (l *lz) run(raw []byte, n int) {
	start := len(l.hist)
	dec := l.c.Decoding()
	if !dec {
		l.hist = append(l.hist, raw...)
	}
	end := start + n
	for i := start; i < end; {
		ln, d, rep := 0, 0, -1
		if !dec {
			ln, d, rep = l.find(i, end)
			if ln >= 3 && ln < 64 && i+1 < end { // lazy
				l.insert(i)
				n2, _, _ := l.find(i+1, end)
				l.uninsert(i, i+1)
				if n2 > ln+1 {
					ln = 0
				}
			}
		}
		st := l.p.state
		if l.bit(b2i(ln >= 2), &l.p.match[st]) == 0 {
			sym := 0
			if !dec {
				sym = int(l.hist[i])
			}
			sym = l.literal(sym, i)
			if dec {
				l.hist = append(l.hist, byte(sym))
			}
			l.p.state = 0
			ln = 1
		} else {
			if l.bit(b2i(rep >= 0), &l.p.rep[st]) != 0 {
				if l.bit(b2i(rep == 0), &l.p.rep0[st]) != 0 {
					rep = 0
				} else if l.bit(b2i(rep == 1), &l.p.repN[0]) != 0 {
					rep = 1
				} else {
					rep = 3 - l.bit(b2i(rep == 2), &l.p.repN[1])
				}
				ln = l.length(ln, 1)
				d = l.p.reps[rep]
				copy(l.p.reps[1:rep+1], l.p.reps[:rep])
				l.p.state = 2
			} else {
				ln = l.length(ln, 0)
				d = l.dist(d, ln)
				copy(l.p.reps[1:], l.p.reps[:3])
				l.p.state = 1
			}
			l.p.reps[0] = d
			if dec {
				for k := 0; k < ln; k++ {
					l.hist = append(l.hist, l.hist[len(l.hist)-d])
				}
			}
		}
		if !dec {
			for k := 0; k < ln; k++ {
				l.insert(i + k)
			}
		}
		i += ln
	}
}

func (l *lz) commit(start int, dec bool) {
	if l.frozen {
		if !dec {
			l.uninsert(start, len(l.hist))
		}
		l.hist, l.p = l.hist[:start], l.sv
		return
	}
	l.d++
	if len(l.hist) >= l.limit {
		l.frozen, l.sv = true, l.p
	}
}

func (l *lz) encode(raw []byte) []byte {
	start := len(l.hist)
	c := crc32.ChecksumIEEE(raw)
	n := len(raw)
	b := []byte{byte(c), byte(c >> 8), byte(c >> 16), byte(n), byte(n >> 8), byte(n >> 16)}
	l.c.Encode(b)
	before := l.p
	l.run(raw, n)
	b = l.c.Finish()
	after := l.p
	l.p, l.hist = before, l.hist[:start]
	l.c.Decode(b[6:])
	l.run(nil, n)
	if !bytes.Equal(l.hist[start:], raw) {
		panic("lz: verify")
	}
	l.p = after
	h := append(b91.Append(longHead(l.i, l.d, raw), b), `"}`...)
	if len(h) >= len(raw) {
		l.uninsert(start, len(l.hist))
		l.hist, l.p = l.hist[:start], before
		return nil
	}
	l.i++
	l.commit(start, false)
	return h
}

func (l *lz) decode(ev []byte) ([]byte, error) {
	b, err := b91.Decode(nil, body(ev))
	if err != nil {
		return nil, err
	}
	start := len(l.hist)
	l.c.Decode(b[6:])
	l.run(nil, int(b[3])|int(b[4])<<8|int(b[5])<<16)
	raw := bytes.Clone(l.hist[start:])
	if c := crc32.ChecksumIEEE(raw); byte(c) != b[0] {
		return nil, errors.New("crc")
	}
	l.commit(start, true)
	return raw, nil
}
