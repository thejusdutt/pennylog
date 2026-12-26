package pennylog

import (
	"context"
	"slices"
	"time"
)

// Lambda wraps a handler so that each invocation is one request. It writes
// what is held at the end of the invocation, when the handler panics (the
// panic goes on), and DeadlineMargin before the context deadline; after that
// point lines are written as they come. Logging calls without a context are
// placed too, as long as invocations run one at a time.
func Lambda[In, Out any](w *Writer, fn func(context.Context, In) (Out, error)) func(context.Context, In) (Out, error) {
	return func(ctx context.Context, in In) (out Out, err error) {
		ctx, r := w.Request(ctx, "")
		w.enter(r)
		if dl, ok := ctx.Deadline(); ok {
			left := time.Until(dl)
			t := time.AfterFunc(left-min(w.o.DeadlineMargin, left/5), r.urgent)
			defer t.Stop()
		}
		done := false
		defer func() {
			// No recover: the panic keeps its own stack trace.
			if !done {
				r.Fail()
			}
			r.End(err)
			w.leave(r)
		}()
		out, err = fn(ctx, in)
		done = true
		return out, err
	}
}

func (w *Writer) enter(r *Request) {
	w.mu.Lock()
	w.running = append(w.running, r)
	w.mu.Unlock()
}

// leave ends an invocation. After the last one the sandbox may freeze or
// vanish, so nothing may stay behind.
func (w *Writer) leave(r *Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if i := slices.Index(w.running, r); i >= 0 {
		w.running = slices.Delete(w.running, i, i+1)
	}
	if len(w.running) == 0 {
		w.flushAll()
		w.report()
	}
}

// urgent writes everything and stops holding lines back.
func (r *Request) urgent() {
	r.w.mu.Lock()
	defer r.w.mu.Unlock()
	if r.ended {
		return
	}
	r.full, r.direct = true, true
	r.w.flush(r)
}
