# Rounds

Costs: CloudWatch $0.50/GB. `k26` adds 26 bytes per event, in case the
PutLogEvents overhead is billed (not confirmed). CPU is priced as Lambda vCPU
time. Every number comes from `internal/lab`.

## Part 1: packed frames (rejected)

Rejected by the user: the output is not readable in the CloudWatch console or
in Datadog. The code is on the branch `packed-experiment`.

Output size as % of input. Synthetic: the first four columns. Real:
go-test-json and loghub (16 system logs).

| round | lambda-api | api-cold | payload | container | go-test | loghub | verdict |
|---|---|---|---|---|---|---|---|
| gzip + base64 per flush | 55.95 | 56.23 | 72.54 | 19.67 | 12.50 | 33.28 | baseline |
| flate + basE91 | 50.49 | 50.59 | 66.25 | 18.13 | 11.45 | 31.42 | kept |
| self-taught dictionary, 32 KB | 25.80 | 31.79 | 21.67 | 16.46 | 10.68 | 25.14 | kept |
| LZ77 + range coder, 128 KB | 22.99 | 29.15 | 19.10 | 17.44 | 10.21 | 23.28 | replaced |
| context mixing, first try | 16.97 | 26.67 | 18.82 | 17.44 | 9.02 | 23.60 | bug: 91% of bytes took the slow path |
| hash lookup fixed | 12.82 | 22.29 | 11.87 | 11.09 | 6.42 | 18.86 | kept |
| timestamps and ids as tokens | 10.48 | 19.25 | 10.40 | 10.01 | 5.49 | 18.53 | kept |
| one-string header, 16-bit checksum, small flag tables | 9.92 | 18.39 | 10.45 | 10.03 | 5.88 | 18.80 | header kept, small tables reverted |
| large flag tables, tuned rates | 9.55 | 17.91 | 9.55 | 9.87 | 4.95 | 17.76 | kept |
| run flags | 9.57 | 17.96 | 9.63 | 9.96 | 5.11 | 17.84 | kept: 13 to 31% less CPU |
| high-nibble flag | 9.72 | 18.50 | 9.82 | 10.00 | 5.32 | 18.05 | net loss, left on the branch as the last commit |

## Part 2: readable events

Saved bytes / events in %. Gate: valid JSON or an untouched line, every line
readable in order, every WARN on its own, exact dropped counts, never larger.

| mode | lambda-api (syn) | payload (syn) | container (syn) | go test (real) | OpenStack JSON | verdict |
|---|---|---|---|---|---|---|
| Group | 41.1 / 82.8 | 4.9 / 49.4 | 47.8 / 74.2 | 40.1 / 81.4 | 20.0 / 39.2 | default |
| `before` as text lines | 50.2 / same | -6.8 / same | 53.4 / same | 43.6 / same | not run | rejected: no typed queries |
| ms times | 43.3 / 82.8 | 5.4 / 49.4 | 49.3 / 74.2 | 43.2 / 81.4 | 20.0 / 39.2 | option |
| collapse | 41.1 / 82.8 | 4.9 / 49.4 | 47.8 / 74.2 | 40.1 / 81.4 | 20.0 / 39.2 | option, no gain on any log here |
| values to 1 KB | 41.1 / 82.8 | 26.9 / 49.4 | 47.8 / 74.2 | 40.1 / 81.4 | 20.0 / 39.2 | option |
| Quiet, 1 in 100 kept | 75.9 / 82.8 | 81.4 / 49.4 | 67.3 / 74.2 | 65.1 / 81.4 (analyze, no sampling) | not run | option |

- The text-line shape was measured with 200 KB events everywhere, so its go
  test figure compares with 39.2% for objects, not 40.1%.
- CPU: 1.5 to 3.5 us per line for grouping on a 2.3 GHz Xeon, about 0.1 points
  of the CloudWatch price. Encoding the original lines is not included.
- Plain text (16 loghub samples) and HDFS (one line per block id) save nothing.
- Why bytes stop here: what is left in a group is messages, field names and
  values. Fewer bytes than that means dropping something, which is what Quiet
  and the levers do.
