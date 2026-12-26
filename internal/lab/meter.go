package lab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/thejusdutt/pennylog"
)

// Prices in dollars, us-east-1.
const (
	CloudWatchByte = 0.50 / (1 << 30) // standard log ingestion
	DatadogByte    = 0.10 / (1 << 30) // ingestion
	DatadogEvent   = 1.70 / 1e6       // indexing, 15 days, annual plan
	VCPUMicro      = 2.9e-11          // one Lambda vCPU for one microsecond
)

// Mode is one configuration of the library.
type Mode struct {
	Name  string
	Opts  *pennylog.Options // nil: lines as they are
	Quiet bool
}

// Result is one measured cell.
type Result struct {
	Mode, Workload string
	In, Out        int // bytes without newlines
	LinesIn        int
	Events         int
	CPU            time.Duration
	Stats          pennylog.Stats
	Err            error // gate failure
}

func (r *Result) cpu() float64 { return float64(r.CPU.Nanoseconds()) / 1e3 * VCPUMicro }

// CloudWatch is the share of the CloudWatch ingestion price saved, CPU
// counted, with k extra bytes billed per event.
func (r *Result) CloudWatch(k int) float64 {
	return 1 - (float64(r.Out+k*r.Events)*CloudWatchByte+r.cpu())/(float64(r.In+k*r.LinesIn)*CloudWatchByte)
}

// Datadog is the share of Datadog ingestion plus indexing saved, CPU counted.
func (r *Result) Datadog() float64 {
	cost := func(b, e int) float64 { return float64(b)*DatadogByte + float64(e)*DatadogEvent }
	return 1 - (cost(r.Out, r.Events)+r.cpu())/cost(r.In, r.LinesIn)
}

type capture struct {
	keep   bool
	events [][]byte
	n, b   int
}

func (c *capture) Write(p []byte) (int, error) {
	c.n++
	c.b += len(p) - 1
	if c.keep {
		c.events = append(c.events, bytes.Clone(p[:len(p)-1]))
	}
	return len(p), nil
}

var errFail = errors.New("failed")

// Run measures m on w and applies the gate to the first pass. CPU is the
// fastest of reps passes and covers parsing, grouping and writing, but not
// the encoding of the original lines.
func Run(m *Mode, w *Workload, reps int) *Result {
	res := &Result{Mode: m.Name, Workload: w.Name}
	res.In, res.LinesIn = w.Size()
	res.In -= res.LinesIn
	if m.Opts == nil {
		res.Out, res.Events = res.In, res.LinesIn
		return res
	}
	o := *m.Opts
	o.GroupBy = w.GroupBy
	if w.Lambda {
		o.MaxBytes = 200 << 10
	}
	for rep := range reps {
		var spent time.Duration
		var st pennylog.Stats
		n, b := 0, 0
		for _, s := range w.Streams {
			c := &capture{keep: rep == 0}
			t0 := time.Now()
			lw := play(c, &o, s)
			spent += time.Since(t0)
			x := lw.Stats()
			st.LinesDropped += x.LinesDropped
			st.LinesIn += x.LinesIn
			n, b = n+c.n, b+c.b
			if rep == 0 {
				if err := Gate(m, &o, s, c.events, x); err != nil {
					res.Err = err
					return res
				}
			}
		}
		if rep == 0 || spent < res.CPU {
			res.CPU = spent
		}
		res.Out, res.Events, res.Stats = b, n, st
	}
	return res
}

func play(out io.Writer, o *pennylog.Options, s Stream) *pennylog.Writer {
	w := pennylog.New(out, o)
	reqs := map[int]*pennylog.Request{}
	var buf []byte
	for _, op := range s {
		buf = append(append(buf[:0], op.Line...), '\n')
		switch {
		case op.Req == 0:
			w.Write(buf)
		case op.Line == nil:
			if r := reqs[op.Req]; r != nil {
				r.End(nil)
				delete(reqs, op.Req)
			}
		default:
			r := reqs[op.Req]
			if r == nil {
				_, r = w.Request(context.Background(), fmt.Sprint(op.Req))
				reqs[op.Req] = r
			}
			r.Write(buf)
		}
	}
	w.Close()
	return w
}
