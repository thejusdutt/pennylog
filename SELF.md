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
