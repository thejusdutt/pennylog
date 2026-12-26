package pennylog

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"time"
)

type field struct{ key, val []byte } // raw JSON, key without quotes

// line is one parsed JSON log line. t, l and m index the time, level and
// message fields, or are -1.
type line struct {
	raw     []byte
	fields  []field
	t, l, m int
	ts      int64 // ns, valid when t >= 0
	repeat  int   // further identical lines folded into this one
}

var (
	timeKeys  = []string{"timestamp", "time", "ts", "@timestamp", "Time"}
	levelKeys = []string{"level", "severity", "lvl", "levelname", "status", "Level"}
	msgKeys   = []string{"message", "msg", "event", "Message"}
)

// Names the output uses itself. A line that already has one of them as an
// ordinary field is written as is.
func reserved(k []byte) bool {
	switch string(k) {
	case "before", "t", "msg", "message", "level", "repeat", "dropped", "request_ms":
		return true
	}
	return false
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	return i
}

// skipString returns the index after the closing quote of the string at i.
func skipString(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				if i = skipString(b, i); i < 0 {
					return -1
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return -1
	}
	s := i
	for i < len(b) && b[i] != ',' && b[i] != '}' && b[i] != ']' && b[i] > ' ' {
		i++
	}
	if i == s {
		return -1
	}
	return i
}

// members splits a JSON object into its fields. The input must be valid
// JSON; members only guards against running off the end.
func members(b []byte, out []field) ([]field, bool) {
	i := skipSpace(b, 0)
	if i >= len(b) || b[i] != '{' {
		return out, false
	}
	i = skipSpace(b, i+1)
	if i < len(b) && b[i] == '}' {
		return out, skipSpace(b, i+1) == len(b)
	}
	for i < len(b) {
		if b[i] != '"' {
			return out, false
		}
		e := skipString(b, i)
		if e < 0 {
			return out, false
		}
		k := b[i+1 : e-1]
		i = skipSpace(b, e)
		if i >= len(b) || b[i] != ':' {
			return out, false
		}
		i = skipSpace(b, i+1)
		e = skipValue(b, i)
		if e < 0 {
			return out, false
		}
		out = append(out, field{k, b[i:e]})
		i = skipSpace(b, e)
		if i >= len(b) {
			return out, false
		}
		if b[i] == '}' {
			return out, skipSpace(b, i+1) == len(b)
		}
		if b[i] != ',' {
			return out, false
		}
		i = skipSpace(b, i+1)
	}
	return out, false
}

func pick(f []field, names []string) int {
	for _, n := range names {
		for i := range f {
			if string(f[i].key) == n {
				return i
			}
		}
	}
	return -1
}

// parseLine reads a JSON line. ok is false when the line cannot be part of a
// group without losing or confusing something. trusted skips validation.
func parseLine(raw []byte, trusted bool) (l line, ok bool) {
	l = line{raw: raw, t: -1, l: -1, m: -1}
	if len(raw) < 2 || raw[0] != '{' || !trusted && !json.Valid(raw) {
		return l, false
	}
	l.fields, ok = members(raw, make([]field, 0, 12))
	if !ok {
		return l, false
	}
	l.t, l.l, l.m = pick(l.fields, timeKeys), pick(l.fields, levelKeys), pick(l.fields, msgKeys)
	if l.l >= 0 && string(l.fields[l.l].key) == "status" && !isLevel(l.fields[l.l].val) {
		l.l = -1 // an HTTP status or an outcome
	}
	if l.t >= 0 {
		if l.ts, ok = parseTime(l.fields[l.t].val); !ok {
			return l, false
		}
	}
	if l.m >= 0 {
		if v := l.fields[l.m].val; v[0] != '"' || len(v) == 2 {
			l.m = -1 // "event":{...} is a field, not a message
		}
	}
	for i := range l.fields {
		if i != l.t && i != l.l && i != l.m && reserved(l.fields[i].key) {
			return l, false
		}
		for j := range i {
			if bytes.Equal(l.fields[i].key, l.fields[j].key) {
				return l, false
			}
		}
	}
	return l, true
}

// parseTime reads an RFC 3339 string or a unix time in s, ms, us or ns.
func parseTime(v []byte) (int64, bool) {
	if v[0] == '"' {
		t, err := time.Parse(time.RFC3339Nano, string(v[1:len(v)-1]))
		if err != nil || t.Year() < 1970 || t.Year() > 2200 {
			return 0, false
		}
		return t.UnixNano(), true
	}
	whole, frac, _ := bytes.Cut(v, []byte("."))
	n, err := strconv.ParseInt(string(whole), 10, 64)
	if err != nil || len(frac) > 9 {
		return 0, false
	}
	// Other lengths are not times but, say, a duration called "time".
	switch len(whole) {
	case 10, 13, 16, 19:
	default:
		return 0, false
	}
	unit := int64(1)
	for n < 1e18 && len(whole) < 19 {
		n *= 10
		unit *= 10
		whole = append(whole[:len(whole):len(whole)], '0')
	}
	for _, c := range frac {
		if c < '0' || c > '9' {
			return 0, false
		}
		unit /= 10
		n += int64(c-'0') * unit
	}
	return n, n >= 1e18 && n < 7258118400e9 // 2001 to 2200; an overflow is negative
}

// levelWords maps names to slog levels. Anything unknown counts as WARN, so
// it is never held back.
func levelWord(b []byte) slog.Level {
	switch string(bytes.ToLower(b)) {
	case "trace", "debug", "verbose", "fine", "finer", "finest":
		return slog.LevelDebug
	case "info", "information", "informational", "notice", "ok", "":
		return slog.LevelInfo
	}
	if len(b) > 5 && (bytes.HasPrefix(b, []byte("INFO+")) || bytes.HasPrefix(b, []byte("DEBUG"))) {
		return slog.LevelInfo // slog's in-between levels, all below WARN
	}
	return slog.LevelWarn
}

// levelOf guesses the level of a raw line. JSON lines are read from their
// level field, text lines from a level word anywhere in them.
func levelOf(l *line, parsed bool) slog.Level {
	if parsed {
		if l.l < 0 {
			return slog.LevelInfo
		}
		v := l.fields[l.l].val
		if v[0] == '"' {
			return levelWord(v[1 : len(v)-1])
		}
		n, err := strconv.Atoi(string(v)) // pino and bunyan: 40 is warn
		if err == nil && n >= 10 && n < 40 {
			return slog.LevelInfo
		}
		return slog.LevelWarn
	}
	return textLevel(l.raw)
}

func isLevel(v []byte) bool {
	if len(v) < 3 || v[0] != '"' {
		return false
	}
	v = v[1 : len(v)-1]
	return loud[string(bytes.ToUpper(v))] || levelWord(v) < slog.LevelWarn
}

func letter(c byte) bool { return c|32 >= 'a' && c|32 <= 'z' || c == '_' }

var loud = map[string]bool{
	"WARN": true, "WARNING": true, "ERROR": true, "ERR": true, "FATAL": true, "PANIC": true,
	"CRITICAL": true, "CRIT": true, "SEVERE": true, "ALERT": true, "EMERG": true, "EMERGENCY": true,
	"warn": true, "warning": true, "error": true, "fatal": true, "panic": true, "critical": true,
	"Traceback": true,
}

func textLevel(b []byte) slog.Level {
	for i := 0; i < len(b); {
		if !letter(b[i]) {
			i++
			continue
		}
		s := i
		for i < len(b) && letter(b[i]) {
			i++
		}
		if i-s <= 9 && loud[string(b[s:i])] {
			return slog.LevelWarn
		}
	}
	return slog.LevelInfo
}
