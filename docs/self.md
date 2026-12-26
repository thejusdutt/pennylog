# Self

How the working method changed, with the numbers behind it. One project and a
handful of rounds: weak evidence. Later rounds may simply be easier or harder.

## Before the record started

Codec work, without written predictions, so nothing here can be scored.

- Hash lookup returned the position just inserted. Found one round late, by
  counting literals after a profile. A hit-rate counter in the first benchmark
  would have shown it at once. Became rule 2.
- 128-entry index in 7 bits. Found by the lab in the same round, because the
  encoder checks its own output and fell back to raw lines. A test at the
  maximum index would have found it before the lab run. Became rule 3.
- Two sweeps failed to start on shell or compile slips.
- **Late requirement change.** The user wants output that reads as it stands in
  the CloudWatch console and Datadog. The whole packed codec (11 rounds) was
  discarded. The question that would have surfaced it at the start: "When you
  open these logs, which screen are you looking at, and may a line there be
  unreadable until a tool decodes it?" The brief listed "not searchable" as a
  documentation item. A drawback of that size should have been put to the user
  as a question before any code. Became rule 1.
- "Recursive improvement" was read as rounds on the library. The user meant the
  session's own way of working. The same habit covers it: repeat an unusual
  request back in one sentence before building on it.

## Rounds

### 1. Group and Quiet end to end

- Plan: Writer, line parser, group rendering, quiet summaries, slog handler, new readable gate, meter with CloudWatch and Datadog costs
- Predicted: Group cuts lambda-api bytes by 43% and events by 80%; Quiet cuts bytes by 75%, 25 min
- Actual: Group cuts lambda-api bytes by 41.1% and events by 82.8%; Quiet cuts bytes by 75.9%. Real go test -json: 40.1% and 81.4%. Plain-text loghub: 0%, as expected
- Took: 2 min (predicted 25)
- Bugs: Five, all found by rereading before the first run: numeric status read as a level, deadlock when a LogValuer logs, request fields lost under WithGroup, dropped count wrong when the budget eats a summary, presence of a level not compared inside a group
- Method: New rule 6: a gate that has never failed proves nothing, so every gate gets mutation tests that must fail it. Target: undetected wrong output

### 2. Prove the gate and the edges

- Plan: Mutation tests for the gate; unit tests for parsing, slog, Lambda panic and deadline, budget, EMF, concurrency; fuzz the parser and renderer
- Predicted: Gate misses 2 of 12 mutations; unit tests find 3 library bugs, 15 min
- Actual: Gate caught 16 of 16 mutations (predicted 2 misses). Tests found 1 library bug (predicted 3): folding two tiny lines made the output grow. Real aws-lambda-go run passes with panic and deadline
- Took: 3 min (predicted 15)
- Bugs: 1, found by the fuzzer within a second; three wrong test expectations of my own
- Method: check.sh now also runs 5 s of fuzzing, because the fuzzer found what 20 hand-written tests did not

### 3. Shape of the earlier lines

- Plan: Compare an array of objects with an array of text lines (time message key=value) and with full lines in an array
- Predicted: Text lines save 14% more bytes than objects on lambda-api, 6 min
- Actual: Text lines save 9.1 points more than objects on lambda-api, 5.6 on container, 4.4 on go test, and lose 11.7 on payloads. Rejected: no typed queries in either product
- Took: 1 min (predicted 6)
- Bugs: none
- Method: No change; the prediction was in the wrong unit (percent against points). Predictions now name the unit

### 4. CLI and HTTP middleware

- Plan: analyze (templates by bytes, saving per mode using the library itself), run (group a child's stdout by id field), net/http middleware
- Predicted: 0 bugs in the library, 2 in the new code; analyze agrees with the lab within 0.5 points on the same file, 10 min
- Actual: analyze equals the lab exactly on go test -json (40.1% bytes, 81.4% events). run passes on exit codes and SIGTERM
- Took: 0 min (predicted 10)
- Bugs: none found; predicted 2
- Method: None. Predicted durations are far too long (see the table at the end), so the next rounds are sized from measured times, not guesses

### 5. Lifecycle review

- Plan: Reread writer.go and lambda.go asking what happens in the Lambda init phase, in long invocations, with nested and concurrent requests, and when the sandbox freezes; write a failing test for each suspicion first
- Predicted: 3 of 4 suspicions are real bugs, 6 min
- Actual: 4 of 4 suspicions were bugs: lines held in the init phase, lines held for the whole of a long invocation, wrong owner after overlapping invocations, budget notice lost at freeze
- Took: 0 min (predicted 6)
- Bugs: 4, all missed by the lab, the fuzzer, the race detector and the fake Runtime API test
- Method: New rule 8: list the lifecycle states (init, running, overlapping, frozen, killed) and write one failing test per state before calling a component done. Target: bugs that replayed workloads cannot reach

### 6. Lifecycle of run and of a plain server

- Plan: Apply rule 8 to run (child killed, background grandchild keeps the pipe open, output fails, unfinished last line) and to a server (kill -9, request never ended)
- Predicted: 2 of 6 states show bugs, 6 min
- Actual: 2 of 6 states had bugs: run hung for as long as a background grandchild lived, and blocked the child when its own output failed
- Took: 1 min (predicted 6)
- Bugs: 2, both found by the new tests before any use
- Method: Rule 8 kept: 6 bugs in two rounds that every earlier check had missed

## Review of the process after round 6

| round | predicted | actual | bugs found | by what |
|---|---|---|---|---|
| 1 | 43% bytes, 80% events, Quiet 75% | 41.1, 82.8, 75.9 | 5 | rereading before the first run |
| 2 | gate misses 2, 3 library bugs | 0 missed, 1 bug | 1 | fuzzer |
| 3 | text lines 14% better | 9 points better on one log, 12 worse on another | 0 | |
| 4 | 2 bugs | 0 found | 0 (2 were there, see round 6) | |
| 5 | 3 of 4 suspicions | 4 of 4 | 4 | one test per lifecycle state |
| 6 | 2 of 6 states | 2 of 6 | 2 | one test per lifecycle state |

**Helped.** One test per lifecycle state (rule 8): 6 bugs in 2 rounds, all in
code that had passed the lab, the race detector, the fuzzer and, for Lambda, a
run on the real runtime. Rereading with fixed questions (rule 7): 5 bugs before
anything ran. The fuzzer: 1 bug in a second.

**Did not show anything.** Gate mutation tests found no hole. They stay,
because a pass now means something, but they improved no number.

**Reverted.** Predicting durations. Rounds 1 to 4 started the clock after most
of the code was written, so the logged minutes are wrong, and no decision ever
used them. The clock in `round.sh` stays, the prediction is gone from the
rules.

**Measuring the wrong thing.** Rounds 1 to 4 were scored on bytes saved. The
six worst bugs were about lines lost or stuck, which no byte count shows.
Round 4 was recorded as bug-free and was not. "Bugs found" is only as good as
the search, so a round now counts as done when its lifecycle list is tested.

**The largest loss** was still the codec: about 15 minutes of work out of 30 and
all of its code. No rule about testing would have saved it; one question to the
user would have.

**How far to trust this.** Six rounds, one project, one author judging its own
work. Round 5 looked for bugs where bugs were likely, so the count says as much
about the code as about the rule. No comparison without the rules exists.
