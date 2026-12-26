# pennylog: cut AWS CloudWatch Logs and Datadog costs in Go

[![ci](https://github.com/thejusdutt/pennylog/actions/workflows/ci.yml/badge.svg)](https://github.com/thejusdutt/pennylog/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/thejusdutt/pennylog.svg)](https://pkg.go.dev/github.com/thejusdutt/pennylog)

pennylog is a Go `slog` handler and AWS Lambda wrapper that lowers the bill for
CloudWatch Logs and Datadog. It groups the log lines of each request into one
structured JSON event, so you send fewer events and fewer bytes. On real
`go test -json` logs that is 40% fewer bytes and 81% fewer events, with no line
dropped.

- Plain JSON you can read in the CloudWatch console, Logs Insights and Datadog.
  No decoder, no agent, no extra infrastructure.
- WARN and ERROR lines go out at once, unchanged, so alarms on them keep
  working.
- Works with `log/slog`, zap, zerolog, `net/http`, containers, and programs in
  other languages through a small CLI.
- Standard library only.

Plain-text logs and services that log one line per request gain nothing; see
[Measured savings](#measured-savings).

```sh
go get github.com/thejusdutt/pennylog
```

The lines of one request become one event:

```json
{"timestamp":"2026-03-09T08:54:41.976Z","level":"INFO","request_id":"1d0d86d1","message":"request completed","status":200,"duration_ms":25.1,
 "before":[{"t":-25.1,"msg":"request received","method":"GET","path":"/v1/cart"},
           {"t":-24.8,"msg":"auth ok","user_id":10432},
           {"t":-22.6,"level":"DEBUG","msg":"cache lookup","hit":true}]}
```

(Line breaks added here; the event is one line.)

## Quick start: Go on AWS Lambda

```go
w := pennylog.New(os.Stdout, nil)
slog.SetDefault(slog.New(w.Handler(nil)))
lambda.Start(pennylog.Lambda(w, handle))
```

To put the request id on every line:

```go
w := pennylog.New(os.Stdout, &pennylog.Options{Attrs: func(ctx context.Context) []slog.Attr {
	lc, _ := lambdacontext.FromContext(ctx)
	return []slog.Attr{slog.String("request_id", lc.AwsRequestID)}
}})
```

### HTTP server or container

```go
w := pennylog.New(os.Stdout, nil)
defer w.Close()
slog.SetDefault(slog.New(w.Handler(nil)))
http.ListenAndServe(":8080", httplog.Handler(w, mux)) // pennylog/httplog
```

Log with `slog.InfoContext(r.Context(), ...)`.

### zap, zerolog and other Go loggers

Give them `w` as the output. In Lambda their lines join the running invocation.
Elsewhere set `GroupBy: []string{"request_id"}`, or give a per-request logger
the `*Request` from `w.Request(ctx, id)`.

### Node.js, Python, Java or anything else

```sh
go install github.com/thejusdutt/pennylog/cmd/pennylog@latest
pennylog run -by request_id -- node server.js
```

This groups the JSON lines on stdout by that field. Linux and macOS only.

## How to read an event

- The top level is the last line of the request, as usual. Its fields can be
  filtered, graphed and faceted.
- Fields in front of `message` hold for every line of the request. Fields
  after it belong to the last line only.
- `before` holds the earlier lines in order. `t` is milliseconds relative to
  `timestamp`, rounded to the microsecond. A line without `level` has the
  level of the event.
- `"message":""` means the last line had no message.
- `"repeat":4` (with `Collapse`) stands for 4 lines alike in all but time.
- WARN and above are never grouped. They go out at once, unchanged, after the
  lines that led up to them. `PlainLevel` moves that limit.
- EMF metric lines (`"_aws"`) pass through untouched. So do text lines, broken
  JSON, and lines with duplicate keys or a field named like one of ours
  (`before`, `t`, `repeat`, `dropped`, `request_ms`).
- If a group would be larger than its lines, the lines are written instead.

## Modes and options

| option | what is lost |
|---|---|
| default (Group) | nothing; time offsets are rounded to 1 us |
| `Quiet` | the lines of successful requests, except the last |
| `Collapse` | the times of repeated lines |
| `TimeDigits: 3` | time below a millisecond |
| `MaxValue: 1024` | the rest of longer values; `...[cut, 5120 bytes]` marks the place |
| `Drop: []string{"x"}` | the named top-level fields |
| `BytesPerMinute` | lines below WARN over the cap; a line reports how many |

`Quiet` writes the last line plus `dropped` (how many lines are gone),
`request_ms`, and `method`, `path`, `route`, `user_id` from the dropped lines
(`Keep` changes that list). A request keeps all its lines when it logs WARN or
above, returns an error, panics, answers 5xx (`httplog`), comes near its
deadline, or takes `Slow` (1 s) or longer. About 1 in 100 successful requests
is kept whole (`KeepOneIn`). `MaxValue`, `TimeDigits` and `Drop` never touch
WARN and above.

## Measured savings

Share of the original removed. CloudWatch is ingestion at $0.50/GB. Datadog is
$0.10/GB ingested plus $1.70 per million events indexed for 15 days. CPU is
counted at Lambda prices. `k26` adds 26 bytes per event, in case AWS bills the
overhead PutLogEvents counts; we could not confirm whether it does.

| log | mode | bytes | events | CloudWatch | with k26 | Datadog |
|---|---|---|---|---|---|---|
| Lambda API, synthetic | Group | 41.1% | 82.8% | 41.1% | 45.9% | 82.4% |
| | Quiet | 75.9% | 82.8% | 75.9% | 76.7% | 82.7% |
| Lambda payload dumps, synthetic | Group | 4.9% | 49.4% | 4.9% | 6.1% | 47.2% |
| | Group, values to 1 KB | 26.9% | 49.4% | 26.9% | 27.5% | 48.3% |
| | Quiet | 81.4% | 49.4% | 81.4% | 80.5% | 51.0% |
| busy server, synthetic | Group | 47.8% | 74.2% | 47.8% | 49.9% | 73.8% |
| | Quiet | 67.3% | 74.2% | 67.2% | 67.8% | 74.1% |
| `go test -json`, real | Group | 40.1% | 81.4% | 40.0% | 46.0% | 81.1% |
| OpenStack, real lines put into JSON | Group | 20.0% | 39.2% | 20.0% | 21.2% | 38.8% |
| Zookeeper, real lines put into JSON | Group | 6.6% | 11.6% | 6.5% | 7.2% | 11.5% |
| HDFS, real lines put into JSON | Group | 0.1% | 0.2% | 0.0% | 0.0% | 0.2% |
| 16 real text logs (loghub) | Group | 0% | 0% | 0% | 0% | 0% |

What to take from this:

- The saving comes from several JSON lines per request that repeat the same
  fields. One line per request, or plain text, saves nothing.
- On Datadog the event count is nearly the whole bill, so Group alone gets
  most of the saving there.
- If CloudWatch forwards to Datadog, you pay both, and both shrink.
- The synthetic logs are ours. Measure your own:

```sh
aws logs tail /aws/lambda/my-fn --since 1h --format short | cut -d' ' -f2- > sample.log
pennylog analyze -gb 500 sample.log
```

The numbers do not include Lambda's own START, END and REPORT lines.

## Searching in Logs Insights and Datadog

None of these queries has been run against a real account.

CloudWatch Logs Insights:

```
filter status >= 500 | fields @timestamp, message, path, duration_ms
```

```
fields jsonParse(@message) as j
| unnest j.before into b
| filter b.msg = "dynamodb query"
| display @timestamp, b.table, b.duration_ms
```

`filter @message like /auth ok/` finds any line. Single positions are fields
too: `before.0.msg`. Insights extracts at most 200 fields per event
([docs](https://docs.aws.amazon.com/AmazonCloudWatch/latest/logs/CWL_AnalyzeLogData-discoverable-fields.html));
`before` comes last so that the main fields are in front.
[`unnest`](https://docs.aws.amazon.com/AmazonCloudWatch/latest/logs/CWL_QuerySyntax-Unnest.html)
needs the `jsonParse` step.

Metric filters see top-level fields as before. They can reach an earlier line
only by position (`$.before[0].msg`), so put what you alarm on at WARN or on
the last line.

Datadog:

```
@status:>=500 service:checkout
@before.msg:"dynamodb query"
```

Datadog can search inside an array of objects but
[cannot make a facet](https://docs.datadoghq.com/logs/explorer/search_syntax/)
from it. So log the numbers you graph on the last line. The names `timestamp`,
`level` and `message` are meant for Datadog's
[JSON preprocessing](https://docs.datadoghq.com/logs/log_configuration/pipelines/).

We also tried `before` as text lines (`"-25.1 auth ok user_id=10432"`). They
save 4 to 9 points more on three logs and lose 12 on payload dumps, and neither
product can compare numbers in them, so they are not offered.

## Limits

- **`kill -9`, an out-of-memory kill or `os.Exit` loses the lines still held**:
  those below WARN of requests in progress, at most `MaxAge` (5 s) old.
  `log.Fatal` calls `os.Exit`. WARN and above are already out.
- Lines below WARN show up when the request ends, not live. Live Tail lags by
  the same amount.
- A line logged without a context can be placed only when one Lambda
  invocation runs at a time. Otherwise it goes out on its own.
- A request longer than `MaxAge` or bigger than `MaxBytes` becomes several
  events. `MaxBytes` is 200 KB in Lambda and 15 KB elsewhere, because
  containerd and Docker split lines at 16 KB (from general knowledge, not
  tested here).
- `slog.SetDefault` also redirects the standard `log` package, at INFO.
  aws-lambda-go reports handler errors that way; pennylog raises those to
  ERROR. Other `log.Print` calls stay at INFO.
- `run` cannot offer `Quiet`: it does not know when a request ends.

## Other ways to reduce CloudWatch Logs costs

- Retention: the default is forever. Storage is $0.03/GB-month.
- Lambda JSON log format with system log level WARN removes the START, END and
  REPORT lines. The slog handler already uses the field names it wants, and
  honors `AWS_LAMBDA_LOG_LEVEL`.
- Essentials log class: $0.25/GB, but no metric filters, subscriptions (so no
  Datadog forwarding), Live Tail or EMF. Halves the CloudWatch price on top of
  what Group saves.
- Lambda can send logs to S3 or Firehose from $0.25/GB. Fine for archives;
  Insights cannot read them.

Prices: [CloudWatch](https://aws.amazon.com/cloudwatch/pricing/),
[log classes](https://docs.aws.amazon.com/AmazonCloudWatch/latest/logs/CloudWatch_Logs_Log_Classes.html),
[PutLogEvents](https://docs.aws.amazon.com/AmazonCloudWatchLogs/latest/APIReference/API_PutLogEvents.html),
[Datadog](https://www.datadoghq.com/pricing/). Our build machine could not open
the AWS and Datadog sites. AWS prices are from an earlier check. Query and
field limits are from search excerpts of the linked pages, Datadog prices from
third-party articles. Check them before you budget.

## Questions

**Why are CloudWatch Logs so expensive?** Ingestion is billed per uncompressed
byte, $0.50/GB in us-east-1, and structured logs repeat the same field names,
timestamps and request ids on every line. Grouping sends the shared parts once.

**Does it sample or drop logs?** Not by default. `Quiet` does, for successful
requests only, and says how many lines it left out.

**Do my metric filters and alarms still work?** Those on WARN and ERROR lines
do. Those on INFO lines work only if the line is the last one of its request.

**Can I use it with the Datadog Forwarder or Agent?** It writes ordinary JSON
lines to stdout, so it should pass through both. That has not been tested.

**How much will I save?** Run `pennylog analyze` on a sample of your own logs.

## Development

`./check.sh` runs vet, race tests, five seconds of fuzzing, the real
aws-lambda-go runtime against a fake Runtime API, and the lab gate.
`go run ./internal/lab/cmd/lab -p 1 -reps 5` prints the table above; add
`-loghub <checkout of github.com/logpai/loghub>` for the system logs.
[docs/rounds.md](docs/rounds.md) has the measurements,
[docs/method.md](docs/method.md) and [docs/self.md](docs/self.md) how the work
was done.

Tested against local fakes only, never on a real AWS or Datadog account.

## License

[MIT](LICENSE)
