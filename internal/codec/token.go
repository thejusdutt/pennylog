package codec

import "math/bits"

// Timestamps and long hex ids leave the text before it is modelled. Each
// becomes one marker byte plus a value coded on its own: timestamps as the
// difference from the stream clock, ids as "new" or "seen k ids ago".
const (
	markTime = 1
	markID   = 2
)

// Timestamp formats. The first 44 are date and time with a separator (T or
// space), a fraction separator (. or ,) and 0 to 9 digits, 10 meaning
// nanoseconds with trailing zeros cut, as Go's RFC3339Nano does.
const (
	fmtEpoch  = 44 // unix seconds, 10 digits
	fmtEpoch3 = 45 // milliseconds, 13 digits
	fmtEpoch6 = 46
	fmtEpoch9 = 47
	fmtHex8   = 48 // unix seconds in hex, as in X-Ray trace ids
	fmtCLF    = 49 // 02/Jan/2006:15:04:05
	nFmt      = 64
)

const (
	nID   = 127 // index+1 must fit 7 bits
	idCtx = 256
)

type id struct {
	b    [16]byte
	next uint8 // id that followed this one last time, plus one
	kind uint8 // 0 uuid, 1 upper-case uuid, else hex digits
}

type tokens struct {
	clock  int64 // ns
	fine   bool  // clock came from a format with ms or better
	inited bool
	fresh  bool // no timestamp yet in this frame

	tfmt  [16][nFmt]counter
	tzero [nFmt][2]counter
	tsign [nFmt][2]counter
	tlen  [16][2][64]counter

	ids   [nID]id
	order [nID]uint8 // most recent first
	nids  int
	prev  uint8 // previous id plus one
	isucc [idCtx]counter
	inew  [idCtx]counter
	idist [2][16]counter
	ikind [32]counter
	inib  [2][32][16]counter
}

func (t *tokens) init() {
	fill := func(c []counter) {
		for i := range c {
			c[i] = cInit
		}
	}
	for i := range t.tfmt {
		fill(t.tfmt[i][:])
	}
	for i := range t.tzero {
		fill(t.tzero[i][:])
		fill(t.tsign[i][:])
	}
	for i := range t.tlen {
		fill(t.tlen[i][0][:])
		fill(t.tlen[i][1][:])
	}
	fill(t.isucc[:])
	fill(t.inew[:])
	fill(t.idist[0][:])
	fill(t.idist[1][:])
	fill(t.ikind[:])
	for i := range t.inib {
		for j := range t.inib[i] {
			fill(t.inib[i][j][:])
			if j >= 8 && j != 12 && j != 16 { // random until shown otherwise
				for k := range t.inib[i][j] {
					t.inib[i][j][k] = cInit | 60
				}
			}
		}
	}
	t.inited = true
}

func (m *Model) bit(bit int, c *counter, limit uint32) int {
	bit = m.c.Bit(bit, min(max(uint32(*c>>16), 32), 65535-32))
	c.update(bit, limit)
	return bit
}

func (m *Model) tree(v, n int, c []counter, limit uint32) int {
	x := 1
	for i := n - 1; i >= 0; i-- {
		x = x<<1 | m.bit(v>>uint(i)&1, &c[x], limit)
	}
	return x - 1<<uint(n)
}

func (m *Model) rawBits(v uint64, n int) uint64 {
	var out uint64
	for i := n - 1; i >= 0; i-- {
		out = out<<1 | uint64(m.c.Bit(int(v>>uint(i)&1), 1<<15))
	}
	return out
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b < 0 {
		q--
	}
	return q
}

var pow10 = [...]int64{1, 10, 100, 1000, 10000, 100000, 1000000, 10000000, 100000000, 1000000000}

func unitOf(f int) int64 {
	switch {
	case f < 44:
		return pow10[9-min(f%11, 9)]
	case f == fmtEpoch3:
		return 1e6
	case f == fmtEpoch6:
		return 1e3
	case f == fmtEpoch9:
		return 1
	}
	return 1e9
}

// lenClass groups formats that share a unit.
func lenClass(f int) int {
	if f < 44 {
		return f % 11
	}
	return min(f-33, 15)
}

// stamp codes one timestamp and returns its value and format.
func (m *Model) stamp(v int64, f int) (int64, int) {
	t := &m.tk
	f = m.tree(f, 6, t.tfmt[m.field>>7&15][:], 60)
	u := unitOf(f)
	last := floorDiv(t.clock, u)
	d := floorDiv(v, u) - last
	fr := b2i(t.fresh)
	if m.bit(b2i(d == 0), &t.tzero[f][fr], 120) != 0 {
		t.fresh = false
		return last * u, f
	}
	neg := m.bit(b2i(d < 0), &t.tsign[f][fr], 120)
	if neg != 0 {
		d = -d
	}
	n := bits.Len64(uint64(d))
	n = m.tree(n&63, 6, t.tlen[lenClass(f)][fr][:], 120)
	if n > 0 {
		d = int64(m.rawBits(uint64(d), n-1) | 1<<uint(n-1))
	} else {
		d = 0
	}
	if neg != 0 {
		d = -d
	}
	v = (last + d) * u
	m.setClock(v, u)
	return v, f
}

func (m *Model) setClock(v, u int64) {
	t := &m.tk
	if u <= 1e6 || !t.fine {
		t.clock = v
		t.fine = u <= 1e6
	}
	t.fresh = false
}

// idTok codes one id and returns it.
func (m *Model) idTok(v *id) *id {
	t := &m.tk
	cx := m.field >> 9 & (idCtx - 1)
	enc := !m.c.Decoding()
	at := -1 // position in t.order
	if enc {
		for i := 0; i < t.nids; i++ {
			if e := &t.ids[t.order[i]]; e.b == v.b && e.kind == v.kind {
				at = i
				break
			}
		}
	}
	succ := -1
	if t.prev > 0 {
		if s := t.ids[t.prev-1].next; s > 0 {
			succ = int(s - 1)
		}
	}
	if succ >= 0 {
		if m.bit(b2i(at >= 0 && int(t.order[at]) == succ), &t.isucc[cx], 60) != 0 {
			return m.touch(uint8(succ))
		}
	}
	if t.nids > 0 && m.bit(b2i(at >= 0), &t.inew[cx], 60) != 0 {
		// Elias gamma over at+1.
		n := bits.Len(uint(at + 1))
		n = m.tree(n, 3, t.idist[0][:], 60)
		x := 0
		if n > 0 {
			x = 1<<uint(n-1) | int(m.rawBits(uint64(at+1), n-1))
		}
		at = min(max(x-1, 0), t.nids-1)
		return m.touch(t.order[at])
	}
	var e id
	if enc {
		e = *v
	}
	e.next = 0
	e.kind = uint8(m.tree(int(e.kind), 5, t.ikind[:], 30))
	digits, u := 32, 1
	if e.kind > 1 {
		digits, u = int(e.kind)+1, 0
	}
	for i := 0; i < digits; i++ {
		sh := 4 * uint(1-i&1)
		nb := m.tree(int(e.b[i/2]>>sh&15), 4, t.inib[u][i][:], 250)
		e.b[i/2] = e.b[i/2]&^(15<<sh) | byte(nb)<<sh
	}
	return m.touch(m.addID(e))
}

func (m *Model) addID(e id) uint8 {
	t := &m.tk
	var s uint8
	if t.nids < nID {
		s = uint8(t.nids)
		t.order[t.nids] = s
		t.nids++
	} else {
		s = t.order[nID-1]
	}
	t.ids[s] = e
	return s
}

func (m *Model) touch(s uint8) *id {
	t := &m.tk
	for i := 0; i < t.nids; i++ {
		if t.order[i] == s {
			copy(t.order[1:i+1], t.order[:i])
			t.order[0] = s
			break
		}
	}
	if t.prev > 0 {
		t.ids[t.prev-1].next = s + 1
	}
	t.prev = s + 1
	return &t.ids[s]
}

func dig(c byte) bool { return c-'0' < 10 }

func num(b []byte) (int64, bool) {
	v := int64(0)
	for _, c := range b {
		if !dig(c) {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	return v, true
}

// days since 1970-01-01, proleptic Gregorian.
func days(y, m, d int64) int64 {
	if m <= 2 {
		y--
		m += 12
	}
	return 365*y + y/4 - y/100 + y/400 + (153*(m-3)+2)/5 + d - 1 - 719468
}

func civil(z int64) (y, m, d int64) {
	z += 719468
	era := z / 146097
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d = doy - (153*mp+2)/5 + 1
	m = mp + 3
	if m > 12 {
		m -= 12
	}
	y = yoe + era*400
	if m <= 2 {
		y++
	}
	return
}

const months = "JanFebMarAprMayJunJulAugSepOctNovDec"

const (
	minClock = 0
	maxClock = 7258118400 // 2200-01-01
)

func put(dst []byte, v int64, n int) []byte {
	for i := n - 1; i >= 0; i-- {
		dst = append(dst, byte('0'+v/pow10[min(i, 9)]%10))
	}
	return dst
}

// appendTime renders v in format f. It must accept any v a hostile frame
// can produce.
func appendTime(dst []byte, v int64, f int) []byte {
	sec := floorDiv(v, 1e9)
	ns := v - sec*1e9
	switch f {
	case fmtEpoch:
		return appendInt(dst, sec)
	case fmtEpoch3:
		return appendInt(dst, floorDiv(v, 1e6))
	case fmtEpoch6:
		return appendInt(dst, floorDiv(v, 1e3))
	case fmtEpoch9:
		return appendInt(dst, v)
	case fmtHex8:
		for i := 28; i >= 0; i -= 4 {
			dst = append(dst, "0123456789abcdef"[sec>>uint(i)&15])
		}
		return dst
	}
	sec = min(max(sec, minClock), maxClock-1)
	y, mo, d := civil(sec / 86400)
	h, mi, s := sec%86400/3600, sec%3600/60, sec%60
	if f == fmtCLF {
		dst = append(put(dst, d, 2), '/')
		dst = append(append(dst, months[mo*3-3:mo*3]...), '/')
		dst = append(put(dst, y, 4), ':')
	} else {
		dst = append(put(dst, y, 4), '-')
		dst = append(put(dst, mo, 2), '-')
		dst = append(put(dst, d, 2), "T "[f/22&1])
	}
	dst = append(put(dst, h, 2), ':')
	dst = append(put(dst, mi, 2), ':')
	dst = put(dst, s, 2)
	if f >= 44 || f%11 == 0 {
		return dst
	}
	n := f % 11
	if n == 10 {
		if ns == 0 {
			return dst
		}
		n = 9
		for ns%10 == 0 {
			ns /= 10
			n--
		}
	} else {
		ns /= pow10[9-n]
	}
	return put(append(dst, ".,"[f/11&1]), ns, n)
}

func appendInt(dst []byte, v int64) []byte {
	if v < 0 {
		v = 0
	}
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + v%10)
		if v /= 10; v == 0 {
			return append(dst, b[i:]...)
		}
	}
}

func clock(b []byte) (int64, bool) { // hh:mm:ss
	if len(b) < 8 || b[2] != ':' || b[5] != ':' {
		return 0, false
	}
	h, ok1 := num(b[:2])
	mi, ok2 := num(b[3:5])
	s, ok3 := num(b[6:8])
	return h*3600 + mi*60 + s, ok1 && ok2 && ok3 && h < 24 && mi < 60 && s < 60
}

// parseTime recognises a timestamp at the start of b. now is the clock, used
// to tell epoch numbers from other numbers.
func parseTime(b []byte, now int64) (v int64, f, n int) {
	if len(b) >= 19 && b[4] == '-' && b[7] == '-' && (b[10] == 'T' || b[10] == ' ') {
		y, ok1 := num(b[:4])
		mo, ok2 := num(b[5:7])
		d, ok3 := num(b[8:10])
		s, ok4 := clock(b[11:])
		if !(ok1 && ok2 && ok3 && ok4) || y < 1970 || y >= 2200 || mo < 1 || mo > 12 || d < 1 || d > 31 {
			return 0, 0, 0
		}
		dn := days(y, mo, d)
		if y2, m2, d2 := civil(dn); y2 != y || m2 != mo || d2 != d {
			return 0, 0, 0
		}
		v = (dn*86400 + s) * 1e9
		if b[10] == ' ' {
			f = 22
		}
		n = 19
		if len(b) > 20 && (b[19] == '.' || b[19] == ',') && dig(b[20]) {
			k := 20
			for k < len(b) && k < 29 && dig(b[k]) {
				k++
			}
			ns, _ := num(b[20:k])
			nd := k - 20
			v += ns * pow10[9-nd]
			if b[19] == ',' {
				f += 11
			}
			if nd >= 7 && b[k-1] != '0' {
				nd = 10
			}
			f += nd
			n = k
		} else if len(b) == 19 || !dig(b[19]) {
			// Inside a stream of trimmed nanoseconds this is a whole second.
		}
		return v, f, n
	}
	if len(b) >= 20 && b[2] == '/' && b[6] == '/' && b[11] == ':' {
		d, ok1 := num(b[:2])
		y, ok2 := num(b[7:11])
		s, ok3 := clock(b[12:])
		mo := int64(0)
		for i := 0; i < 36; i += 3 {
			if string(b[3:6]) == months[i:i+3] {
				mo = int64(i/3 + 1)
			}
		}
		if ok1 && ok2 && ok3 && mo > 0 && y >= 1970 && y < 2200 && d >= 1 {
			dn := days(y, mo, d)
			if y2, m2, d2 := civil(dn); y2 == y && m2 == mo && d2 == d {
				return (dn*86400 + s) * 1e9, fmtCLF, 20
			}
		}
		return 0, 0, 0
	}
	if now == 0 && b[0] != '1' {
		return 0, 0, 0
	}
	k := 0
	for k < len(b) && k < 20 && dig(b[k]) {
		k++
	}
	if k == 10 || k == 13 || k == 16 || k == 19 {
		v, _ = num(b[:k])
		v *= pow10[19-k]
		if v >= 1e18 && v < 4e18 && (now == 0 || abs(v-now) < 400*86400*1e9) {
			return v, fmtEpoch + (k-10)/3, k
		}
	}
	return 0, 0, 0
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func hexv(c byte) int {
	switch {
	case dig(c):
		return int(c - '0')
	case c-'a' < 6:
		return int(c-'a') + 10
	case c-'A' < 6:
		return int(c-'A') + 10
	}
	return -1
}

// parseID recognises a uuid or a run of 16 to 32 hex digits, or an 8-digit
// hex time close to the clock.
func parseID(b []byte, now int64) (e id, tv int64, n int) {
	lower, upper := 0, 0
	k := 0
	for k < len(b) && k < 32 {
		h := hexv(b[k])
		if h < 0 {
			break
		}
		if b[k] >= 'a' {
			lower++
		} else if b[k] >= 'A' {
			upper++
		}
		e.b[k/2] |= byte(h << (4 * uint(1-k&1)))
		k++
	}
	if k == 8 && len(b) >= 36 && b[8] == '-' && b[13] == '-' && b[18] == '-' && b[23] == '-' {
		j := 8
		for i := 9; i < 36; i++ {
			if i == 13 || i == 18 || i == 23 {
				continue
			}
			h := hexv(b[i])
			if h < 0 {
				j = 0
				break
			}
			if b[i] >= 'a' {
				lower++
			} else if b[i] >= 'A' {
				upper++
			}
			e.b[j/2] |= byte(h << (4 * uint(1-j&1)))
			j++
		}
		if j == 32 && (lower == 0 || upper == 0) {
			if upper > 0 {
				e.kind = 1
			}
			return e, 0, 36
		}
		return e, 0, 0
	}
	if upper > 0 {
		return e, 0, 0
	}
	if k == 8 && now > 0 {
		v := int64(e.b[0])<<24 | int64(e.b[1])<<16 | int64(e.b[2])<<8 | int64(e.b[3])
		if abs(v-now/1e9) < 86400 {
			return e, v * 1e9, 8
		}
	}
	if k >= 16 && lower > 0 {
		e.kind = uint8(k - 1)
		if k&1 == 1 {
			e.b[k/2] &= 0xf0
		}
		return e, 0, k
	}
	return e, 0, 0
}

func appendID(dst []byte, e *id) []byte {
	const lo, up = "0123456789abcdef", "0123456789ABCDEF"
	if e.kind > 1 {
		for i := 0; i <= int(e.kind); i++ {
			dst = append(dst, lo[e.b[i/2]>>(4*uint(1-i&1))&15])
		}
		return dst
	}
	t := lo
	if e.kind == 1 {
		t = up
	}
	for i, c := range e.b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			dst = append(dst, '-')
		}
		dst = append(dst, t[c>>4], t[c&15])
	}
	return dst
}
