package lab

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strconv"

	"pennylog/internal/b91"
	"pennylog/internal/codec"
)

// maxRaw is the buffer size at which baseline packers flush by themselves.
const maxRaw = 64 << 10

// framer turns raw lines into one event and back. Encode returns nil when
// it cannot help.
type framer interface {
	encode(raw []byte) []byte
	decode(ev []byte) ([]byte, error)
}

// packer is the shared buffering rule for the baselines.
type packer struct {
	f   framer
	buf []byte
	out [][]byte
}

func (p *packer) Line(l []byte, plain bool) {
	if plain {
		p.Flush()
		p.out = append(p.out, l)
		return
	}
	if len(p.buf)+len(l) >= maxRaw {
		p.Flush()
	}
	p.buf = append(append(p.buf, l...), '\n')
}

func (p *packer) Flush() {
	if len(p.buf) == 0 {
		return
	}
	if ev := p.f.encode(p.buf); ev != nil && len(ev) < len(p.buf) {
		p.out = append(p.out, ev)
	} else {
		for _, l := range bytes.SplitAfter(p.buf, []byte("\n")) {
			if len(l) > 0 {
				p.out = append(p.out, bytes.Clone(l[:len(l)-1]))
			}
		}
	}
	p.buf = p.buf[:0]
}

func (p *packer) Close() [][]byte { p.Flush(); return p.out }

func packed(name string, f func() framer) *Method {
	return &Method{Name: name, New: func(bool) Sink { return &packer{f: f()} },
		Decode: func(evs [][]byte) ([][]byte, error) {
			d := f()
			var out [][]byte
			for _, e := range evs {
				if !bytes.HasPrefix(e, []byte(`{"pl":`)) {
					out = append(out, e)
					continue
				}
				raw, err := d.decode(e)
				if err != nil {
					return nil, err
				}
				for _, l := range bytes.SplitAfter(raw, []byte("\n")) {
					if len(l) > 0 {
						out = append(out, bytes.Clone(l[:len(l)-1]))
					}
				}
			}
			return out, nil
		}}
}

func body(ev []byte) []byte {
	if i := bytes.Index(ev, []byte(`"z":"`)); i > 0 {
		return ev[i+5 : len(ev)-2]
	}
	return ev[bytes.IndexByte(ev, ' ')+1 : len(ev)-2]
}

// longHead is the header from the first sketch of the format.
func longHead(i, d int, raw []byte) []byte {
	return fmt.Appendf(nil, `{"pl":1,"level":"INFO","g":"k3v9x2abc","i":%d,"d":%d,"n":%d,"z":"`, i, d, bytes.Count(raw, []byte("\n")))
}

type rawSink struct{ out [][]byte }

func (r *rawSink) Line(l []byte, _ bool) { r.out = append(r.out, l) }
func (r *rawSink) Flush()                {}
func (r *rawSink) Close() [][]byte       { return r.out }

// Raw sends every line as is.
var Raw = &Method{Name: "raw", New: func(bool) Sink { return &rawSink{} },
	Decode: func(e [][]byte) ([][]byte, error) { return e, nil }}

type gzipB64 struct{ zw *gzip.Writer }

func (g *gzipB64) encode(raw []byte) []byte {
	var b bytes.Buffer
	if g.zw == nil {
		g.zw, _ = gzip.NewWriterLevel(&b, 9)
	} else {
		g.zw.Reset(&b)
	}
	g.zw.Write(raw)
	g.zw.Close()
	h := longHead(0, 0, raw)
	h = base64.StdEncoding.AppendEncode(h, b.Bytes())
	return append(h, `"}`...)
}

func (g *gzipB64) decode(ev []byte) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(string(body(ev)))
	if err != nil {
		return nil, err
	}
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// flateB91 optionally keeps the first dict bytes of the stream as a preset
// dictionary; 0 turns that off.
type flateB91 struct {
	dict   int
	hist   []byte
	i, d   int
	frozen bool
}

func (g *flateB91) window() []byte { return g.hist[max(0, len(g.hist)-32<<10):] }

func (g *flateB91) learn(raw []byte) {
	if g.dict == 0 || g.frozen {
		return
	}
	g.hist = append(g.hist, raw...)
	g.d++
	g.frozen = len(g.hist) >= g.dict
}

func (g *flateB91) encode(raw []byte) []byte {
	var b bytes.Buffer
	zw, _ := flate.NewWriterDict(&b, 9, g.window())
	zw.Write(raw)
	zw.Close()
	back, err := io.ReadAll(flate.NewReaderDict(bytes.NewReader(b.Bytes()), g.window()))
	if err != nil || !bytes.Equal(back, raw) {
		return nil
	}
	c := crc32.ChecksumIEEE(raw)
	h := b91.Append(longHead(g.i, g.d, raw), append([]byte{byte(c), byte(c >> 8), byte(c >> 16)}, b.Bytes()...))
	h = append(h, `"}`...)
	if len(h) < len(raw) {
		g.i++
		g.learn(raw)
	}
	return h
}

func (g *flateB91) decode(ev []byte) ([]byte, error) {
	b, err := b91.Decode(nil, body(ev))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(flate.NewReaderDict(bytes.NewReader(b[3:]), g.window()))
	if err != nil {
		return nil, err
	}
	if c := crc32.ChecksumIEEE(raw); byte(c) != b[0] || byte(c>>8) != b[1] {
		return nil, errors.New("crc")
	}
	g.learn(raw)
	return raw, nil
}

// mix is the codec package behind a selectable header.
type mix struct {
	m      *codec.Model
	freeze int
	short  bool
	i, d   int
}

func (g *mix) head(raw []byte) []byte {
	if !g.short {
		return longHead(g.i, g.d, raw)
	}
	h := append([]byte(`{"pl":"k3v9x2ab-`), strconv.Itoa(g.i)...)
	return append(h, ' ')
}

func (g *mix) learn() {
	if !g.m.Frozen() {
		g.d++
		if g.m.History() >= g.freeze {
			g.m.Freeze()
		}
	}
	g.i++
}

func (g *mix) encode(raw []byte) []byte {
	z, ok := g.m.Encode(nil, raw, nil)
	if !ok {
		return nil
	}
	h := append(b91.Append(g.head(raw), z), `"}`...)
	if len(h) >= len(raw) {
		g.m.Discard()
		return nil
	}
	g.m.Commit()
	g.learn()
	return h
}

func (g *mix) decode(ev []byte) ([]byte, error) {
	b, err := b91.Decode(nil, body(ev))
	if err != nil {
		return nil, err
	}
	raw, err := g.m.Decode(b, nil)
	if err != nil {
		return nil, err
	}
	raw = bytes.Clone(raw)
	g.m.Commit()
	g.learn()
	return raw, nil
}

// Baselines are the methods the real writer is compared with.
func Baselines() []*Method {
	return []*Method{
		Raw,
		packed("gzip+base64", func() framer { return &gzipB64{} }),
		packed("flate+base91", func() framer { return &flateB91{} }),
		packed("flate+base91+self-dict 32K", func() framer { return &flateB91{dict: 32 << 10} }),
		packed("lz+range 128K", func() framer { return newLZ(128 << 10) }),
		packed("mix 128K", func() framer { return &mix{m: codec.New(), freeze: 128 << 10} }),
		packed("mix 128K, short header", func() framer { return &mix{m: codec.New(), freeze: 128 << 10, short: true} }),
	}
}
