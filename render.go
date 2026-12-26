package pennylog

import (
	"bytes"
	"strconv"
	"unicode/utf8"
)

// find returns the value of key k in l, trying position hint first.
func (l *line) find(k []byte, hint int) []byte {
	if hint < len(l.fields) && bytes.Equal(l.fields[hint].key, k) {
		return l.fields[hint].val
	}
	for i := range l.fields {
		if bytes.Equal(l.fields[i].key, k) {
			return l.fields[i].val
		}
	}
	return nil
}

func (l *line) own(i int) bool { return i != l.t && i != l.l && i != l.m }

// sameFields reports whether two lines differ in nothing but time.
func sameFields(a, b *line) bool {
	if len(a.fields) != len(b.fields) || a.t != b.t || a.m != b.m {
		return false
	}
	for i := range a.fields {
		if i != a.t && (!bytes.Equal(a.fields[i].key, b.fields[i].key) || !bytes.Equal(a.fields[i].val, b.fields[i].val)) {
			return false
		}
	}
	return true
}

func appendField(dst []byte, key []byte, val []byte) []byte {
	dst = append(append(append(dst, '"'), key...), '"', ':')
	return append(append(dst, val...), ',')
}

// appendMS writes ns as milliseconds with at most digits decimals.
func appendMS(dst []byte, ns int64, digits int) []byte {
	unit := int64(1e6)
	for range digits {
		unit /= 10
	}
	half := unit / 2
	if ns < 0 {
		half = -half
	}
	v := (ns + half) / unit
	if v < 0 {
		dst = append(dst, '-')
		v = -v
	}
	scale := 1e6 / unit
	dst = strconv.AppendInt(dst, v/scale, 10)
	if f := v % scale; f != 0 {
		dst = append(dst, '.')
		for f != 0 {
			scale /= 10
			dst = append(dst, byte('0'+f/scale))
			f %= scale
		}
	}
	return dst
}

func (o *Options) offsetDigits() int {
	if o.TimeDigits > 0 && o.TimeDigits < 6 {
		return max(0, o.TimeDigits-3)
	}
	return 3
}

// head writes the opening of the event: time and level of the last line, the
// fields all lines share, its message, then its other fields.
func head(dst []byte, lines []line, share int) []byte {
	last := &lines[len(lines)-1]
	dst = append(dst, '{')
	if last.t >= 0 {
		dst = appendField(dst, last.fields[last.t].key, last.fields[last.t].val)
	}
	if last.l >= 0 {
		dst = appendField(dst, last.fields[last.l].key, last.fields[last.l].val)
	}
	for i := range last.fields {
		if last.own(i) && i < 64 && share>>uint(i)&1 != 0 {
			dst = appendField(dst, last.fields[i].key, last.fields[i].val)
		}
	}
	if last.m >= 0 {
		dst = appendField(dst, last.fields[last.m].key, last.fields[last.m].val)
	} else {
		dst = append(dst, `"message":"",`...)
	}
	for i := range last.fields {
		if last.own(i) && (i >= 64 || share>>uint(i)&1 == 0) {
			dst = appendField(dst, last.fields[i].key, last.fields[i].val)
		}
	}
	return dst
}

// shared returns a bit per field of the last line: set when every line has
// the same key and value.
func shared(lines []line) int {
	last := &lines[len(lines)-1]
	mask := 0
	for i := range last.fields {
		if i >= 63 || !last.own(i) {
			continue
		}
		all := true
		for j := range lines[:len(lines)-1] {
			if !bytes.Equal(lines[j].find(last.fields[i].key, i), last.fields[i].val) {
				all = false
				break
			}
		}
		if all {
			mask |= 1 << uint(i)
		}
	}
	return mask
}

func (l *line) has(share int, last *line, k []byte, hint int) bool {
	if hint < 63 && share>>uint(hint)&1 != 0 && hint < len(last.fields) && bytes.Equal(last.fields[hint].key, k) {
		return true
	}
	for i := range last.fields {
		if i < 63 && share>>uint(i)&1 != 0 && bytes.Equal(last.fields[i].key, k) {
			return true
		}
	}
	return false
}

// renderGroup writes two or more lines as one event.
func (o *Options) renderGroup(dst []byte, lines []line) []byte {
	n := len(lines) - 1
	last := &lines[n]
	share := shared(lines)
	dst = head(dst, lines, share)
	if last.repeat > 0 {
		dst = append(strconv.AppendInt(append(dst, `"repeat":`...), int64(last.repeat+1), 10), ',')
	}
	dst = append(dst, `"before":[`...)
	for j := range lines[:n] {
		l := &lines[j]
		dst = append(dst, '{')
		if l.t >= 0 {
			dst = append(appendMS(append(dst, `"t":`...), l.ts-last.ts, o.offsetDigits()), ',')
		}
		if l.l >= 0 && (last.l < 0 || !bytes.Equal(l.fields[l.l].val, last.fields[last.l].val)) {
			dst = appendField(dst, []byte("level"), l.fields[l.l].val)
		}
		if l.m >= 0 {
			dst = appendField(dst, []byte("msg"), l.fields[l.m].val)
		}
		for i := range l.fields {
			if l.own(i) && !l.has(share, last, l.fields[i].key, i) {
				dst = appendField(dst, l.fields[i].key, l.fields[i].val)
			}
		}
		if l.repeat > 0 {
			dst = append(strconv.AppendInt(append(dst, `"repeat":`...), int64(l.repeat+1), 10), ',')
		}
		if dst[len(dst)-1] == ',' {
			dst = dst[:len(dst)-1]
		}
		dst = append(dst, '}', ',')
	}
	dst[len(dst)-1] = ']'
	return append(dst, '}')
}

// renderSummary writes the last line plus kept fields of the others, how many
// lines were dropped and how long the request took.
func (o *Options) renderSummary(dst []byte, lines []line, dropped int, took int64) []byte {
	last := &lines[len(lines)-1]
	dst = head(dst, lines, shared(lines))
	for _, k := range o.Keep {
		kb := []byte(k)
		if last.find(kb, 0) != nil {
			continue
		}
		for j := len(lines) - 2; j >= 0; j-- {
			if v := lines[j].find(kb, 0); v != nil {
				dst = appendField(dst, kb, v)
				break
			}
		}
	}
	if took > 0 {
		dst = append(appendMS(append(dst, `"request_ms":`...), took, 0), ',')
	}
	dst = strconv.AppendInt(append(dst, `"dropped":`...), int64(dropped), 10)
	return append(dst, '}')
}

// trim applies the lossy levers to one line in place. It reports whether
// anything changed, in which case raw no longer matches.
func (o *Options) trim(l *line) bool {
	changed := false
	if len(o.Drop) > 0 {
		out := l.fields[:0]
		t, lv, m := -1, -1, -1
		for i, f := range l.fields {
			drop := false
			if l.own(i) {
				for _, k := range o.Drop {
					drop = drop || string(f.key) == k
				}
			}
			if drop {
				changed = true
				continue
			}
			switch i {
			case l.t:
				t = len(out)
			case l.l:
				lv = len(out)
			case l.m:
				m = len(out)
			}
			out = append(out, f)
		}
		l.fields, l.t, l.l, l.m = out, t, lv, m
	}
	if o.TimeDigits > 0 && l.t >= 0 {
		if v := cutTime(l.fields[l.t].val, o.TimeDigits); v != nil {
			l.fields[l.t].val = v
			l.ts, _ = parseTime(v)
			changed = true
		}
	}
	if o.MaxValue > 0 {
		for i := range l.fields {
			if i != l.t && i != l.l && len(l.fields[i].val) > o.MaxValue {
				if v := capValue(l.fields[i].val, o.MaxValue); len(v) < len(l.fields[i].val) {
					l.fields[i].val = v
					changed = true
				}
			}
		}
	}
	return changed
}

// render rebuilds a trimmed line as an ordinary JSON object.
func (l *line) render(dst []byte) []byte {
	dst = append(dst, '{')
	for _, f := range l.fields {
		dst = appendField(dst, f.key, f.val)
	}
	if dst[len(dst)-1] == ',' {
		dst = dst[:len(dst)-1]
	}
	return append(dst, '}')
}

// cutTime shortens the fraction of an RFC 3339 string to n digits, or
// returns nil when there is nothing to cut.
func cutTime(v []byte, n int) []byte {
	if len(v) < 22 || v[0] != '"' || v[20] != '.' {
		return nil
	}
	e := 21
	for e < len(v) && v[e] >= '0' && v[e] <= '9' {
		e++
	}
	if e-21 <= n {
		return nil
	}
	return append(append(make([]byte, 0, len(v)), v[:21+n]...), v[e:]...)
}

// capValue shortens a JSON value to about n bytes and says how long it was.
// Strings stay strings, objects stay objects, arrays stay arrays.
func capValue(v []byte, n int) []byte {
	size := strconv.Itoa(len(v))
	switch v[0] {
	case '"':
		e := 1
		for e < len(v)-1 {
			step := 1
			if v[e] == '\\' {
				step = 2
				if v[e+1] == 'u' {
					step = 6
					// Keep surrogate pairs together.
					if e+12 < len(v) && v[e+6] == '\\' && v[e+7] == 'u' && v[e+2]|32 == 'd' && v[e+3] >= '8' {
						step = 12
					}
				}
			} else if v[e] >= utf8.RuneSelf {
				_, step = utf8.DecodeRune(v[e:])
			}
			if e+step > n {
				break
			}
			e += step
		}
		out := append(make([]byte, 0, e+32), v[:e]...)
		out = append(out, "...[cut, "...)
		return append(append(out, size...), ` bytes]"`...)
	case '{':
		fs, ok := members(v, nil)
		if !ok {
			return v
		}
		out := []byte{'{'}
		for _, f := range fs {
			val := f.val
			room := n - len(out) - len(f.key) - 4
			if room < 24 {
				break
			}
			if len(val) > room {
				val = capValue(val, room)
			}
			out = appendField(out, f.key, val)
		}
		return append(append(append(out, `"...":"cut, `...), size...), ` bytes"}`...)
	case '[':
		out := []byte{'['}
		for i := skipSpace(v, 1); i < len(v) && v[i] != ']'; {
			e := skipValue(v, i)
			if e < 0 || len(out)+e-i > n {
				break
			}
			out = append(append(out, v[i:e]...), ',')
			if i = skipSpace(v, e); i < len(v) && v[i] == ',' {
				i = skipSpace(v, i+1)
			}
		}
		return append(append(append(out, `"...cut, `...), size...), ` bytes"]`...)
	}
	return v
}
