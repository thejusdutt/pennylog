package lab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/thejusdutt/pennylog"
)

// TestShapes prices the "before" array as text lines (time, message,
// key=value) by rewriting group output. Run with -v to see the table.
func TestShapes(t *testing.T) {
	ws := Synthetic()
	if g, err := GoTest("testdata"); err == nil {
		ws = append(ws, g)
	}
	for _, w := range ws {
		var in, obj, text int
		for _, s := range w.Streams {
			c := &capture{keep: true}
			o := &pennylog.Options{GroupBy: w.GroupBy, MaxBytes: 200 << 10}
			play(c, o, s)
			for _, op := range s {
				in += len(op.Line)
			}
			for _, e := range c.events {
				obj += len(e)
				i := bytes.LastIndex(e, []byte(`,"before":[{`))
				if i < 0 {
					text += len(e)
					continue
				}
				var tl []string
				var arr []json.RawMessage
				json.Unmarshal(e[i+10:len(e)-1], &arr)
				for _, a := range arr {
					kvs, _ := object(a)
					var b strings.Builder
					for _, f := range kvs {
						switch f.k {
						case "t":
							b.WriteString(f.v)
						case "msg", "level":
							b.WriteString(" " + strings.Trim(f.v, `"`))
						default:
							v := f.v
							if v[0] == '"' && !strings.ContainsAny(v, ` =\`) {
								v = strings.Trim(v, `"`)
							}
							fmt.Fprintf(&b, " %s=%s", f.k, v)
						}
					}
					q, _ := json.Marshal(b.String())
					tl = append(tl, string(q))
				}
				text += i + len(`,"before":[]}`) + len(strings.Join(tl, ","))
			}
		}
		p := func(n int) float64 { return 100 * (1 - float64(n)/float64(in)) }
		t.Logf("%-16s bytes saved: objects %.1f%%, text lines %.1f%%", w.Name, p(obj), p(text))
	}
}
