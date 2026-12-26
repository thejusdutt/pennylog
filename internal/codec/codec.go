// Package codec compresses small groups of log lines against the history of
// their own stream.
//
// Two match pointers guess the next byte. The first stays aligned with an
// earlier line even across changed fields, the second follows the longest
// recent context. A guess costs a tiny fraction of a bit when it is usually
// right. Bytes that neither pointer guesses are coded bit by bit with a mix
// of context models (previous bytes, field name, position in the value).
//
// A Model learns from every committed frame until Freeze. After that each
// frame starts from the frozen state and leaves no trace, so frames do not
// depend on each other.
package codec

import (
	"bytes"
	"errors"
	"hash/crc32"
	"math/bits"
	"os"
	"strconv"
	"strings"

	"pennylog/internal/rc"
)

// MaxRaw is the largest frame the decoder will produce.
const MaxRaw = 4 << 20

// MaxHistory is how much history a model keeps while it is still learning.
const MaxHistory = 256 << 10

const (
	nLit    = 7 // literal context models
	nIn     = nLit + 1
	litBits = 16 // log2 of counters per literal model
	hBits   = 15 // log2 of hash table entries
	nFlag   = 5
	fIn     = nFlag + 1
	stMax   = 2047
)

// K: sweep knobs, temporary.
var K = [16]int{10, 250, 14, 250, 250, 40, 30, 14, 16, 8, 32}
var flBits = 14

func init() {
	for i, f := range strings.Split(os.Getenv("K"), ",") {
		if f != "" {
			K[i], _ = strconv.Atoi(f)
		}
	}
	flBits = K[7]
}

var (
	// ErrCorrupt reports a frame that fails its checksum: damaged, or
	// decoded against the wrong history.
	ErrCorrupt = errors.New("codec: checksum mismatch")
	errSize    = errors.New("codec: frame too large")
)

var (
	squashT  [4096]uint16
	stretchT [4096]int16
	recipT   [1024]int32
	confT    [1024]int32
)

func init() {
	for i := range squashT {
		x := (i-2048)*2816/2048 + 2816
		k, f := x/64, int32(x%64)
		if k >= len(squashKnots)-1 {
			k, f = len(squashKnots)-2, 64
		}
		p := (squashKnots[k]*(64-f) + squashKnots[k+1]*f) / 64
		squashT[i] = uint16(min(max(p, 24), 65535-24))
	}
	j := 0
	for i := range stretchT {
		for j < 4095 && int(squashT[j]) < i<<4+8 {
			j++
		}
		stretchT[i] = int16(j - 2048)
	}
	for i := range recipT {
		recipT[i] = int32(65536 * 2 / (2*i + 3))
	}
}

func squash(x int32) uint32 {
	if x > stMax {
		x = stMax
	}
	if x < -stMax {
		x = -stMax
	}
	return uint32(squashT[x+2048])
}

// A counter is a 22-bit probability of a one with a 10-bit hit count, which
// sets the learning rate.
type counter uint32

const cInit counter = 1 << 31

func (c counter) st() int32 { return int32(stretchT[c>>20]) }

func (c *counter) update(bit int, limit uint32) {
	v := uint32(*c)
	n := v & 1023
	p := int32(v >> 10)
	t := int32(0)
	if bit != 0 {
		t = 1<<22 - 1
	}
	p += int32(int64(t-p) * int64(recipT[n]) >> 16)
	if n < limit {
		n++
	}
	*c = counter(uint32(p)<<10 | n)
}

type slot [16]counter // [0] is the context check

// small is the state cheap enough to copy for every frame.
type small struct {
	fw     [2][64][fIn]int32
	end    [16]counter
	useTok counter
	runs   [256]counter
	nib    [256]counter // is the high nibble as predicted
	noRun  bool         // the last run flag failed; go byte by byte to the miss
	order  [256]counter // order-0 bits
	lw     [8 * 16][nIn]int32

	hist  uint64 // last 8 bytes
	norm  uint32 // hash with digit runs folded
	field uint32 // hash of the current key or previous word
	tok   uint32
	pos   uint32 // bytes since the field began
	class byte
	run   bool   // inside a folded digit run
	ptr   [2]int // match pointers, 0 = none
	mlen  [2]uint32
	miss  [2]uint32 // hit history bits, 1 = miss
	first int       // where the previous frame started
	tk    tokens
}

type htUndo struct {
	t, h uint32
	old  int32
}

type flagUndo struct {
	i   uint32
	old counter
}

type slotUndo struct {
	t, i uint32
	old  slot
}

// Model is the learned state of one stream.
type Model struct {
	small
	lit    [nLit][]slot
	flag   []counter
	fu     []flagUndo
	mark   [nLit][]uint32 // epoch of the last journal entry per slot
	epoch  uint32
	ht     [2][]int32
	hbuf   []byte
	frozen bool

	saved *small
	saveN int
	hu    []htUndo
	su    []slotUndo

	c    rc.Coder
	out  []byte
	text []byte
	vals []tokVal
}

// New returns a model that has seen only the built-in seed.
func New() *Model {
	m := &Model{saved: new(small)}
	for i := range m.lit {
		m.lit[i] = make([]slot, 1<<(litBits-4))
		for j := range m.lit[i] {
			for k := range m.lit[i][j] {
				m.lit[i][j][k] = cInit
			}
			m.lit[i][j][0] = 0
		}
		m.mark[i] = make([]uint32, 1<<(litBits-4))
	}
	for i := range m.ht {
		m.ht[i] = make([]int32, 1<<hBits)
	}
	m.flag = make([]counter, 2*nFlag<<flBits)
	for i := range m.flag {
		m.flag[i] = cInit
	}
	for s := range m.fw {
		for i := range m.fw[s] {
			for j := range m.fw[s][i] {
				m.fw[s][i][j] = 65536 * int32(K[5]) / 100
			}
		}
	}
	m.tk.init()
	m.useTok = cInit
	for i := range m.runs {
		m.runs[i], m.nib[i] = cInit, cInit
	}
	for i := range m.end {
		m.end[i] = cInit
	}
	for i := range m.order {
		m.order[i] = cInit
	}
	for i := range m.lw {
		for j := range m.lw[i] {
			m.lw[i][j] = 65536 * int32(K[6]) / 100
		}
	}
	m.hbuf = append(m.hbuf, '\n') // position 0 means "no match"
	m.hist = '\n'
	return m
}

// Freeze stops learning.
func (m *Model) Freeze() { m.frozen = true }

// Frozen reports whether Freeze was called.
func (m *Model) Frozen() bool { return m.frozen }

// History returns the size of the learned text.
func (m *Model) History() int { return len(m.hbuf) }

func (m *Model) begin() {
	*m.saved = m.small
	m.saveN = len(m.hbuf)
	m.hu, m.su, m.fu = m.hu[:0], m.su[:0], m.fu[:0]
	m.epoch++
}

func (m *Model) rollback() {
	for i := len(m.hu) - 1; i >= 0; i-- {
		u := &m.hu[i]
		m.ht[u.t][u.h] = u.old
	}
	for i := len(m.fu) - 1; i >= 0; i-- {
		u := &m.fu[i]
		m.flag[u.i] = u.old
	}
	for i := range m.su {
		u := &m.su[i]
		m.lit[u.t][u.i] = u.old
	}
	m.small = *m.saved
	m.hbuf = m.hbuf[:m.saveN]
}

func hash(a, b uint32) uint32 {
	h := a*0x2c1b3c6d + b*0x297a2d39 + 0x9e3779b9
	h ^= h >> 15
	return h * 0x85ebca6b
}

// classes: 0 other, 1 lower, 2 upper, 3 digit, 4 space, 5 quote, 6 '{[(',
// 7 '}])', 8 ',', 9 ':=', 10 '-_', 11 './', 12 newline, 13 high bit
var classT = func() (t [256]byte) {
	for i := range t {
		c := byte(i)
		switch {
		case c >= 'a' && c <= 'z':
			t[i] = 1
		case c >= 'A' && c <= 'Z':
			t[i] = 2
		case c >= '0' && c <= '9':
			t[i] = 3
		case c == ' ' || c == '\t':
			t[i] = 4
		case c == '"' || c == '\'':
			t[i] = 5
		case c == '{' || c == '[' || c == '(':
			t[i] = 6
		case c == '}' || c == ']' || c == ')':
			t[i] = 7
		case c == ',' || c == ';':
			t[i] = 8
		case c == ':' || c == '=':
			t[i] = 9
		case c == '-' || c == '_':
			t[i] = 10
		case c == '.' || c == '/':
			t[i] = 11
		case c == '\n':
			t[i] = 12
		case c >= 128:
			t[i] = 13
		}
	}
	return
}()

// push appends c to the history and moves all contexts forward.
func (m *Model) push(c byte) {
	n := int32(len(m.hbuf)) // index the old context only now, after lookups
	m.insert(0, m.h0(), n)
	m.insert(1, m.h1(), n)
	m.advance(c)
}

// advance is push without indexing, for text that is already indexed.
func (m *Model) advance(c byte) {
	m.hbuf = append(m.hbuf, c)
	m.hist = m.hist<<8 | uint64(c)
	cl := classT[c]
	m.class = cl
	if cl == 3 {
		if !m.run {
			m.norm = m.norm<<5 ^ hash('0', 1)>>12
			m.run = true
		}
	} else {
		m.run = false
		m.norm = m.norm<<5 ^ hash(uint32(c), 1)>>12
	}
	m.pos++
	switch cl {
	case 1, 2, 3, 10:
		m.tok = hash(m.tok, uint32(c))
	case 9, 4:
		if m.tok != 0 {
			m.field = m.tok
		}
		m.tok, m.pos = 0, 0
	case 5:
		if m.pos == 1 {
			m.pos = 0
		}
	case 8, 6, 7:
		m.tok, m.pos = 0, 0
	case 12:
		m.tok, m.pos, m.field = 0, 0, 0
	}
}

func (m *Model) h0() uint32 { // last 6 bytes
	return uint32((m.hist<<16)*0x9e3779b97f4a7c15>>(64-hBits)) & (1<<hBits - 1)
}

func (m *Model) h1() uint32 { return (m.norm * 0x9e3779b1) >> (32 - hBits) }

func (m *Model) insert(t, h uint32, n int32) {
	m.hu = append(m.hu, htUndo{t, h, m.ht[t][h]})
	m.ht[t][h] = n
}

func (m *Model) lookup() int {
	n := len(m.hbuf)
	if p := int(m.ht[0][m.h0()]); p > 0 && p < n {
		return p
	}
	if p := int(m.ht[1][m.h1()]); p > 0 && p < n {
		return p
	}
	return 0
}

func dot(w *[fIn]int32, x *[fIn]int32) int32 {
	s := int64(0)
	for i := range w {
		s += int64(w[i]) * int64(x[i])
	}
	return int32(s >> 16)
}

// guess codes whether pointer s predicts the next byte.
func (m *Model) guess(s int, e byte, hit int) int {
	ml := uint32(bits.Len32(m.mlen[s]))
	ms := m.miss[s]
	x1 := uint32(byte(m.hist))
	ee := uint32(e)
	var ix [nFlag]uint32
	ix[0] = min(ml, 7)<<5 | ms&31
	ix[1] = hash(ee|ms&3<<8, m.field) >> (32 - flBits)
	ix[2] = hash(ee|x1<<8|min(ml, 4)<<16, 7) >> (32 - flBits)
	ix[3] = hash(m.field+min(m.pos, 40), ms&7) >> (32 - flBits)
	ix[4] = hash(ee|uint32(m.hist&0xffffff)<<8, 9) >> (32 - flBits)
	var x [fIn]int32
	for i := range ix {
		ix[i] += uint32(s*nFlag+i) << flBits
		x[i] = m.flag[ix[i]].st()
	}
	x[nFlag] = 256
	w := &m.fw[s][min(ml, 7)<<3|ms&7]
	p := squash(dot(w, &x))
	hit = m.c.Bit(hit, p)
	err := (int32(hit)<<16 - int32(p)) * int32(K[0])
	for i := range w {
		w[i] += (x[i]*(err>>6) + 1<<11) >> 12
	}
	for i := range ix {
		c := &m.flag[ix[i]]
		m.fu = append(m.fu, flagUndo{ix[i], *c})
		c.update(hit, uint32(K[1]))
	}
	return hit
}

func (m *Model) slotFor(t int, h uint32) *slot {
	i := h >> (32 - (litBits - 4))
	sl := &m.lit[t][i]
	if m.mark[t][i] != m.epoch {
		m.mark[t][i] = m.epoch
		m.su = append(m.su, slotUndo{uint32(t), i, *sl})
	}
	if chk := counter(h&0xfffff | 1<<20); sl[0] != chk {
		for k := range sl {
			sl[k] = cInit
		}
		sl[0] = chk
	}
	return sl
}

// literal codes a byte that both pointers missed.
func (m *Model) literal(sym byte, e0 byte) byte {
	h := m.hist
	var cx [nLit]uint32
	cx[0] = hash(uint32(h&0xff), 1)
	cx[1] = hash(uint32(h&0xffff), 2)
	cx[2] = hash(uint32(h&0xffffff), 3)
	cx[3] = hash(uint32(h), uint32(h>>32&0xff))
	cx[4] = hash(m.field, min(m.pos, 60)<<8|4)
	cx[5] = hash(m.field, uint32(h&0xff)<<8|5)
	cx[6] = hash(uint32(e0), uint32(m.class)<<8|6)
	// Most misses swap a digit for a digit, so ask first whether the high
	// half is as predicted; if so only the low half is left to code.
	hi := uint32(e0 >> 4)
	same := &m.nib[(uint32(m.class)<<4|hi)&255]
	c0 := uint32(1)
	b := 7
	if m.bit(b2i(uint32(sym>>4) == hi), same, 250) != 0 {
		c0 = 16 | hi
		b = 3
	}
	var sl [nLit]*slot
	var x [nIn]int32
	for {
		nib := uint32(1)
		for i := range cx {
			h := cx[i]
			if b == 3 {
				h = hash(h, c0)
			}
			sl[i] = m.slotFor(i, h)
		}
		for {
			for i := range sl {
				x[i] = sl[i][nib].st()
			}
			o := &m.order[c0]
			x[nLit] = o.st()
			w := &m.lw[(int(m.class)<<3|b)&127]
			s := int64(0)
			for i := range w {
				s += int64(w[i]) * int64(x[i])
			}
			p := squash(int32(s >> 16))
			bit := m.c.Bit(int(sym>>uint(b))&1, p)
			err := (int32(bit)<<16 - int32(p)) * int32(K[2]) >> 6
			for i := range w {
				w[i] += (x[i]*err + 1<<11) >> 12
			}
			for i := range sl {
				sl[i][nib].update(bit, 250)
			}
			o.update(bit, 250)
			c0 = c0<<1 | uint32(bit)
			nib = (nib<<1 | uint32(bit)) & 15
			b--
			if b == 3 || b < 0 {
				break
			}
		}
		if b < 0 {
			return byte(c0)
		}
	}
}

func (m *Model) step(s int, hit bool) {
	if hit {
		m.mlen[s]++
		m.miss[s] <<= 1
	} else {
		m.mlen[s] = 0
		m.noRun = false
		m.miss[s] = m.miss[s]<<1 | 1
	}
	m.ptr[s]++
}

// code runs one byte through the model in either direction.
func (m *Model) code(sym byte) byte {
	n := len(m.hbuf)
	a, b := m.ptr[0], m.ptr[1]
	var ea, eb byte
	useA, useB := a > 0 && a < n, false
	if useA {
		ea = m.hbuf[a]
	}
	if b == 0 || b >= n || b == a || m.miss[1]&1 != 0 {
		b = m.lookup()
		if b != m.ptr[1] {
			m.ptr[1], m.mlen[1] = b, 0
		}
	}
	if b > 0 && b < n {
		eb = m.hbuf[b]
		useB = !useA || eb != ea
	}
	var c byte
	done := false
	if useA {
		if m.guess(0, ea, b2i(sym == ea)) != 0 {
			c, done = ea, true
		}
	}
	if !done && useB {
		if m.guess(1, eb, b2i(sym == eb)) != 0 {
			c, done = eb, true
		}
	}
	if !done {
		c = m.literal(sym, ea)
	}
	m.push(c)
	if a > 0 && a < n {
		m.step(0, c == ea)
	}
	if b > 0 && b < n {
		m.step(1, c == eb)
		// The aligned pointer keeps missing while the other one hits.
		if (!useA || bits.OnesCount32(m.miss[0]&0xffff) >= 8) && m.mlen[1] >= 8 {
			m.ptr[0], m.mlen[0], m.miss[0] = m.ptr[1], m.mlen[1], 0
			m.ptr[1] = 0
		}
	}
	return c
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (m *Model) endBit(line, bit int) int {
	c := &m.end[min(line, len(m.end)-1)]
	p := min(max(uint32(*c>>16), 64), 65535-64)
	bit = m.c.Bit(bit, p)
	c.update(bit, 60)
	return bit
}

// token looks for a timestamp or id at raw[i], which must start a word.
func token(raw []byte, i int, now int64) (t tokVal, n int) {
	c := raw[i]
	if hexv(c) < 0 {
		return
	}
	if i > 0 {
		if p := classT[raw[i-1]]; p >= 1 && p <= 3 {
			return
		}
	}
	if dig(c) && len(raw)-i >= 10 {
		if t.v, t.f, n = parseTime(raw[i:], now); n > 0 {
			return
		}
	}
	if t.e, t.v, n = parseID(raw[i:], now); n == 8 {
		t.f = fmtHex8
	}
	return
}

type tokVal struct {
	v int64
	f int
	e id
}

// tokenize splits raw into text with markers and the marked values.
func (m *Model) tokenize(raw []byte) {
	m.text, m.vals = m.text[:0], m.vals[:0]
	now := m.tk.clock
	word := false // previous byte is a letter or digit
	for i := 0; i < len(raw); {
		c := raw[i]
		cl := classT[c]
		if !word && cl >= 1 && cl <= 3 {
			if t, n := token(raw, i, now); n > 0 {
				k := byte(markTime)
				if t.v == 0 {
					k = markID
				} else {
					now = t.v
				}
				m.text = append(m.text, k)
				m.vals = append(m.vals, t)
				i += n
				word = true
				continue
			}
		}
		word = cl >= 1 && cl <= 3
		m.text = append(m.text, c)
		i++
	}
}

// raw is newline-terminated lines.
func (m *Model) encodeBody(raw []byte) {
	line, nv := 0, 0
	tok := bytes.IndexByte(raw, markTime) < 0 && bytes.IndexByte(raw, markID) < 0
	m.bit(b2i(tok), &m.useTok, 250)
	text := raw
	if tok {
		m.tokenize(raw)
		text = m.text
	}
	for i := 0; i < len(text); {
		if r := m.runLen(); r > 0 {
			hit := i+r <= len(text) && string(text[i:i+r]) == string(m.hbuf[m.ptr[0]:m.ptr[0]+r])
			if m.runBit(b2i(hit), r) != 0 {
				i += r
				continue
			}
		}
		c := text[i]
		i++
		m.code(c)
		switch {
		case c == '\n':
			m.endBit(line, b2i(i == len(text)))
			line++
		case tok && c == markTime:
			m.stamp(m.vals[nv].v, m.vals[nv].f)
			nv++
		case tok && c == markID:
			m.idTok(&m.vals[nv].e)
			nv++
		}
	}
}

// runLen returns how many bytes one run flag would cover here: a stretch
// the aligned pointer is sure about, free of newlines and markers.
func (m *Model) runLen() int {
	if m.noRun || m.mlen[0] < uint32(K[8]) {
		return 0
	}
	a := m.ptr[0]
	end := min(a+K[10], len(m.hbuf))
	r := 0
	for a+r < end {
		if c := m.hbuf[a+r]; c == '\n' || c == markTime || c == markID {
			break
		}
		r++
	}
	if r < K[9] {
		return 0
	}
	return r
}

// runBit codes the flag for a run of r bytes and, if set, takes them.
func (m *Model) runBit(hit, r int) int {
	c := &m.runs[hash(m.field, uint32(m.hbuf[m.ptr[0]]))>>24]
	if m.bit(hit, c, 120) == 0 {
		m.noRun = true
		return 0
	}
	a := m.ptr[0]
	for i := 0; i < r; i++ {
		m.advance(m.hbuf[a+i])
	}
	m.ptr[0] = a + r
	m.mlen[0] += uint32(r)
	m.miss[0] = 0
	m.ptr[1], m.mlen[1] = 0, 0
	return 1
}

func (m *Model) decodeBody(limit int) error {
	line := 0
	m.out = m.out[:0]
	tok := m.bit(0, &m.useTok, 250) != 0
	for {
		if r := m.runLen(); r > 0 {
			n := len(m.hbuf)
			if m.runBit(0, r) != 0 {
				m.out = append(m.out, m.hbuf[n:]...)
				if len(m.out) >= limit {
					return errSize
				}
				continue
			}
		}
		c := m.code(0)
		switch {
		case tok && c == markTime:
			v, f := m.stamp(0, 0)
			m.out = appendTime(m.out, v, f)
		case tok && c == markID:
			m.out = appendID(m.out, m.idTok(nil))
		default:
			m.out = append(m.out, c)
			if c == '\n' {
				if m.endBit(line, 0) != 0 {
					return nil
				}
				line++
			}
		}
		if len(m.out) >= limit {
			return errSize
		}
		if m.c.Overrun() > 16 {
			return ErrCorrupt
		}
	}
}

// prime shows the model text without coding it, then points it at the start
// of a frame.
func (m *Model) prime(p []byte) {
	m.tk.fresh = true
	m.tk.prev = 0
	m.tokenize(p)
	nv := 0
	for _, c := range m.text {
		m.push(c)
		switch c {
		case markID:
			m.touch(m.addID(m.vals[nv].e))
			nv++
		case markTime:
			nv++
		}
	}
	if len(p) > 0 {
		m.push('\n')
	}
	m.tk.prev = 0
	m.hist, m.norm, m.field, m.tok, m.pos, m.run, m.class = '\n', 0, 0, 0, 0, false, 12
	m.ptr = [2]int{m.first, 0}
	m.mlen, m.miss = [2]uint32{8, 0}, [2]uint32{}
	m.noRun = false
	m.first = len(m.hbuf)
}

const crcLen = 2

func sum(b []byte) uint32 { return crc32.ChecksumIEEE(b) & 0xffff }

// Encode appends the compressed form of raw, which must end in a newline.
// prime is text both sides know, such as the frame header. The result has
// been decoded and compared. The model is unchanged until Commit.
func (m *Model) Encode(dst, raw, prime []byte) ([]byte, bool) {
	if len(raw) == 0 || len(raw) > MaxRaw || raw[len(raw)-1] != '\n' {
		return dst, false
	}
	start := len(dst)
	s := sum(raw)
	dst = append(dst, byte(s), byte(s>>8))
	m.begin()
	m.prime(prime)
	m.c.Encode(dst)
	m.encodeBody(raw)
	dst = m.c.Finish()
	m.rollback()
	got, err := m.Decode(dst[start:], prime)
	if err != nil || string(got) != string(raw) {
		m.rollback()
		return dst[:start], false
	}
	return dst, true
}

// Decode returns the lines of one frame. The slice is valid until the next
// call. The model keeps what it learned until Commit or Discard.
func (m *Model) Decode(src, prime []byte) ([]byte, error) {
	if len(src) < crcLen {
		return nil, ErrCorrupt
	}
	want := uint32(src[0]) | uint32(src[1])<<8
	m.begin()
	m.prime(prime)
	m.c.Decode(src[crcLen:])
	if err := m.decodeBody(MaxRaw); err != nil {
		m.rollback()
		return nil, err
	}
	raw := m.out
	if sum(raw) != want {
		m.rollback()
		return nil, ErrCorrupt
	}
	return raw, nil
}

// Commit ends a successful Encode or Decode. A learning model keeps the
// frame, a frozen one forgets it.
func (m *Model) Commit() {
	if m.frozen {
		m.rollback()
	}
	m.saveN = len(m.hbuf)
	m.hu, m.su, m.fu = m.hu[:0], m.su[:0], m.fu[:0]
}

// Discard drops the last Encode or Decode.
func (m *Model) Discard() { m.rollback() }
