package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-lambda-go/lambdacontext"

	"github.com/thejusdutt/pennylog"
)

func handle(ctx context.Context, in struct{ Case string }) (string, error) {
	slog.InfoContext(ctx, "start", "case", in.Case)
	slog.Info("no context passed", "n", 1)
	switch in.Case {
	case "warn":
		slog.Warn("careful")
		slog.Info("after the warning")
	case "slow-to-deadline":
		time.Sleep(520 * time.Millisecond)
	case "error":
		slog.Info("end")
		return "", errors.New("handler failed")
	case "panic":
		panic("boom")
	}
	slog.Info("end")
	return "ok", nil
}

func main() {
	w := pennylog.New(os.Stdout, &pennylog.Options{Attrs: func(ctx context.Context) []slog.Attr {
		lc, _ := lambdacontext.FromContext(ctx)
		return []slog.Attr{slog.String("request_id", lc.AwsRequestID)}
	}})
	slog.SetDefault(slog.New(w.Handler(nil)))
	lambda.Start(pennylog.Lambda(w, handle))
}
