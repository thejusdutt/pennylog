// Command pennylog estimates what the library saves on a real log file and
// groups the output of programs written in any language.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/thejusdutt/pennylog"
)

const usage = `usage:
  pennylog analyze [-by keys] [-gb n] [-top n] [file]
      Rank the messages of a JSON or text log by bytes and estimate the
      saving of each mode. Reads stdin without a file.
  pennylog run [-by keys] [-ms] [-max n] -- command [args]
      Run a command and group its JSON log lines by request id. Lines without
      an id, text lines, WARN and above, and stderr pass through unchanged.
`

const defaultBy = "request_id,requestId,req_id,trace_id,traceId,dd.trace_id,correlation_id"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	code := 0
	switch os.Args[1] {
	case "analyze":
		err = analyzeCmd(os.Args[2:])
	case "run":
		code, err = runCmd(os.Args[2:], os.Stdout)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pennylog:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func analyzeCmd(args []string) error {
	fs := flag.NewFlagSet("analyze", flag.ExitOnError)
	by := fs.String("by", defaultBy, "fields that identify a request, first match wins")
	gb := fs.Float64("gb", 0, "GB of logs per month, to print dollars")
	top := fs.Int("top", 15, "how many messages to list")
	fs.Parse(args)
	var in io.Reader = os.Stdin
	if fs.NArg() > 0 {
		f, err := os.Open(fs.Arg(0))
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	r, err := analyze(in, strings.Split(*by, ","))
	if err != nil {
		return err
	}
	r.print(os.Stdout, *top, *gb)
	return nil
}

func runCmd(args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	by := fs.String("by", defaultBy, "fields that identify a request, first match wins")
	ms := fs.Bool("ms", false, "cut timestamps to milliseconds")
	maxv := fs.Int("max", 0, "cut field values to about this many bytes")
	fs.Parse(args)
	if fs.NArg() == 0 {
		return 2, errors.New("run: no command")
	}
	o := &pennylog.Options{GroupBy: strings.Split(*by, ","), MaxValue: *maxv}
	if *ms {
		o.TimeDigits = 3
	}
	w := pennylog.New(out, o)
	cmd := exec.Command(fs.Arg(0), fs.Args()[1:]...)
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	p, child, err := os.Pipe()
	if err != nil {
		return 1, err
	}
	defer p.Close()
	cmd.Stdout = child
	// As a container's main process this must pass signals on and stay until
	// the child is gone, or the last lines are lost.
	sig := make(chan os.Signal, 8)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2)
	err = cmd.Start()
	child.Close()
	if err != nil {
		return 127, err
	}
	go func() {
		for s := range sig {
			cmd.Process.Signal(s)
		}
	}()
	k := &keepGoing{w: w}
	copied := make(chan struct{})
	go func() {
		io.Copy(k, p)
		close(copied)
	}()
	err = cmd.Wait()
	select {
	case <-copied:
	case <-time.After(time.Second):
		// Either a background process still has our pipe, or our own output is
		// slow. The command is done, so stop waiting for more, but take what is
		// in the pipe already; Close below ends the stream.
		p.SetReadDeadline(time.Now())
		<-copied
		drain(k, p)
	}
	cerr := k.err
	if e := w.Close(); cerr == nil {
		cerr = e
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), cerr
		}
		return ee.ExitCode(), cerr
	}
	if err == nil {
		err = cerr
	}
	return 0, err
}

// drain copies what p holds right now, at most 1 MB, the largest a pipe gets
// by default. It does not wait for more.
func drain(w io.Writer, p *os.File) {
	p.SetReadDeadline(time.Time{})
	c, err := p.SyscallConn()
	if err != nil {
		return
	}
	b := make([]byte, 64<<10)
	for left := 1 << 20; left > 0; {
		n := 0
		c.Read(func(fd uintptr) bool {
			n, _ = syscall.Read(int(fd), b)
			return true
		})
		if n <= 0 {
			return
		}
		w.Write(b[:n])
		left -= n
	}
}

// keepGoing remembers the first write error but goes on reading, so that a
// full disk or closed output never blocks the child.
type keepGoing struct {
	w   io.Writer
	err error
}

func (k *keepGoing) Write(b []byte) (int, error) {
	if _, err := k.w.Write(b); err != nil && k.err == nil {
		k.err = err
	}
	return len(b), nil
}
