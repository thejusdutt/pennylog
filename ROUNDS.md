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

