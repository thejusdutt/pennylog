package lab

import (
	"bytes"
	"fmt"
	"time"
)

// Prices, us-east-1.
const (
	DollarsPerByte = 0.50 / (1 << 30) // CloudWatch Logs standard ingestion
	DollarsPerUs   = 2.9e-11          // one Lambda vCPU for one microsecond
	// ByteUs is how many microseconds of vCPU one ingested byte pays for.
	ByteUs = DollarsPerByte / DollarsPerUs
)

// Sink receives the lines of one stream and returns the events written.
type Sink interface {
	Line(line []byte, plain bool)
	Flush()
	Close() [][]byte // events without trailing newline
}

// Method builds one Sink per stream and knows how to undo it.
type Method struct {
	Name   string
	New    func(lambda bool) Sink
	Decode func(events [][]byte) ([][]byte, error)
}

// Result is one measured cell.
type Result struct {
	Method, Workload    string
	RawBytes, RawEvents int
	Bytes, Events       int
	CPU                 time.Duration
	Err                 error // gate failure
}

// Cost in dollars with k extra bytes charged per event.
func (r *Result) Cost(k int) float64 {
	return float64(r.Bytes+k*r.Events)*DollarsPerByte + float64(r.CPU.Nanoseconds())/1e3*DollarsPerUs
}

// RawCost is the price of sending every line as is.
func (r *Result) RawCost(k int) float64 {
	return float64(r.RawBytes+k*r.RawEvents) * DollarsPerByte
}

// Saving is the share of the raw price that is gone, CPU included.
func (r *Result) Saving(k int) float64 { return 1 - r.Cost(k)/r.RawCost(k) }

// Run measures m on w and applies the gate. The CPU figure is the fastest
// of reps runs and covers everything the sink does.
func Run(m *Method, w *Workload, reps int) *Result {
	res := &Result{Method: m.Name, Workload: w.Name}
	for rep := 0; rep < reps; rep++ {
		var spent time.Duration
		bytesOut, events, rawB, rawE := 0, 0, 0, 0
		for _, s := range w.Streams {
			sink := m.New(w.Lambda)
			t0 := time.Now()
			for _, op := range s {
				if op.Line == nil {
					sink.Flush()
				} else {
					sink.Line(op.Line, op.Plain)
				}
			}
			evs := sink.Close()
			spent += time.Since(t0)
			for _, e := range evs {
				bytesOut += len(e)
			}
			events += len(evs)
			for _, op := range s {
				if op.Line != nil {
					rawB += len(op.Line)
					rawE++
				}
			}
			if rep == 0 {
				if err := gate(m, s, evs); err != nil {
					res.Err = err
					return res
				}
			}
		}
		if rep == 0 || spent < res.CPU {
			res.CPU = spent
		}
		res.Bytes, res.Events, res.RawBytes, res.RawEvents = bytesOut, events, rawB, rawE
	}
	return res
}

// gate checks that every line comes back byte for byte in order, that every
// WARN and ERROR line is an event of its own, and that nothing grew.
func gate(m *Method, s Stream, evs [][]byte) error {
	got, err := m.Decode(evs)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	i, raw, out, e := 0, 0, 0, 0
	for _, op := range s {
		if op.Line == nil {
			continue
		}
		if i >= len(got) || !bytes.Equal(got[i], op.Line) {
			return fmt.Errorf("line %d not recovered", i)
		}
		i++
		raw += len(op.Line)
		if op.Plain {
			for e < len(evs) && !bytes.Equal(evs[e], op.Line) {
				e++
			}
			if e == len(evs) {
				return fmt.Errorf("line %d is WARN or above but not plain", i-1)
			}
			e++
		}
	}
	if i != len(got) {
		return fmt.Errorf("%d extra lines", len(got)-i)
	}
	for _, ev := range evs {
		out += len(ev)
	}
	if out > raw {
		return fmt.Errorf("output %d larger than input %d", out, raw)
	}
	return nil
}
