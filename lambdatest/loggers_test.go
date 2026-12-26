package lambdatest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/thejusdutt/pennylog"
)

// Real zap and zerolog, grouped by a field and through a request.
func TestLoggers(t *testing.T) {
	loggers := map[string]func(io.Writer) (info, warn func(msg string)){
		"zap": func(w io.Writer) (func(string), func(string)) {
			core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(w), zap.InfoLevel)
			l := zap.New(core).With(zap.String("request_id", "r1"))
			return func(m string) { l.Info(m) }, func(m string) { l.Warn(m) }
		},
		"zerolog": func(w io.Writer) (func(string), func(string)) {
			l := zerolog.New(w).With().Timestamp().Str("request_id", "r1").Logger()
			return func(m string) { l.Info().Msg(m) }, func(m string) { l.Warn().Msg(m) }
		},
	}
	for name, mk := range loggers {
		for _, by := range []string{"field", "request"} {
			var b bytes.Buffer
			w := pennylog.New(&b, &pennylog.Options{GroupBy: []string{"request_id"}})
			var out io.Writer = w
			if by == "request" {
				_, r := w.Request(context.Background(), "r1")
				out = r
			}
			info, warn := mk(out)
			info("one")
			info("two")
			warn("careful")
			info("three")
			info("four")
			w.Close()
			ls := strings.Split(strings.TrimSpace(b.String()), "\n")
			if len(ls) != 3 || !strings.Contains(ls[1], "careful") {
				t.Fatalf("%s by %s: %s", name, by, b.String())
			}
			for _, i := range []int{0, 2} {
				var m struct {
					RequestID string `json:"request_id"`
					Before    []struct {
						T   *float64
						Msg string
					}
				}
				if err := json.Unmarshal([]byte(ls[i]), &m); err != nil || m.RequestID != "r1" || len(m.Before) != 1 || m.Before[0].T == nil {
					t.Errorf("%s by %s: %v %s", name, by, err, ls[i])
				}
			}
		}
	}
}
