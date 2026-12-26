package pennylog_test

import (
	"context"
	"log/slog"
	"os"

	"github.com/thejusdutt/pennylog"
)

// noTime keeps the example output stable.
var noTime = &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
	if a.Key == "timestamp" {
		return slog.Attr{}
	}
	return a
}}

// The lines of one request become one readable JSON event.
func Example() {
	w := pennylog.New(os.Stdout, nil)
	log := slog.New(w.Handler(noTime))

	ctx, req := w.Request(context.Background(), "r-42")
	log.InfoContext(ctx, "request received", "path", "/v1/cart")
	log.InfoContext(ctx, "auth ok", "user_id", 10432)
	log.InfoContext(ctx, "request completed", "status", 200)
	req.End(nil)
	// Output:
	// {"level":"INFO","request_id":"r-42","message":"request completed","status":200,"before":[{"msg":"request received","path":"/v1/cart"},{"msg":"auth ok","user_id":10432}]}
}

// WARN and above are written at once as their own unchanged lines, after the
// lines that led up to them.
func Example_errors() {
	w := pennylog.New(os.Stdout, nil)
	log := slog.New(w.Handler(noTime))

	ctx, req := w.Request(context.Background(), "r-43")
	log.InfoContext(ctx, "request received", "path", "/v1/pay")
	log.InfoContext(ctx, "calling gateway")
	log.ErrorContext(ctx, "gateway timeout", "attempt", 3)
	req.End(nil)
	// Output:
	// {"level":"INFO","request_id":"r-43","message":"calling gateway","before":[{"msg":"request received","path":"/v1/pay"}]}
	// {"level":"ERROR","message":"gateway timeout","attempt":3,"request_id":"r-43"}
}
