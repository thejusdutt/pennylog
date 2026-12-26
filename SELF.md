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
