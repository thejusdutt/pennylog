package pennylog

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestKill documents what kill -9 costs: lines below WARN that are still
// held, and nothing else.
func TestKill(t *testing.T) {
	if os.Getenv("PENNYLOG_CHILD") != "" {
		w := New(os.Stdout, nil)
		log := slog.New(w.Handler(nil))
		ctx, _ := w.Request(context.Background(), "r")
		log.InfoContext(ctx, "context")
		log.ErrorContext(ctx, "bad")
		log.InfoContext(ctx, "held")
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Second)
	}
	c := exec.Command(os.Args[0], "-test.run=TestKill")
	c.Env = append(os.Environ(), "PENNYLOG_CHILD=1")
	out, _ := c.Output()
	s := string(out)
	if !strings.Contains(s, "context") || !strings.Contains(s, "bad") || strings.Contains(s, "held") {
		t.Fatal(s)
	}
}

// A request that is never ended still gets its lines out.
func TestForgottenEnd(t *testing.T) {
	b, w, log := setup(&Options{Quiet: true, MaxAge: 40 * time.Millisecond})
	ctx, _ := w.Request(context.Background(), "r")
	log.InfoContext(ctx, "a")
	log.InfoContext(ctx, "b")
	time.Sleep(120 * time.Millisecond)
	if ls := b.lines(); len(ls) != 1 || strings.Contains(ls[0], "dropped") {
		t.Fatal(ls)
	}
}
