#!/bin/sh
# Everything that must hold before a commit, run side by side.
cd "$(dirname "$0")" || exit 1
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
run() { n=$1; shift; { "$@" >"$t/$n" 2>&1 || { echo "FAIL $n"; tail -40 "$t/$n"; touch "$t/failed"; }; } & }
run fmt sh -c 'test -z "$(gofmt -l . | tee /dev/stderr)"'
run vet go vet ./...
run race go test -race ./...
run gate go run ./internal/lab/cmd/lab -brief
[ -d lambdatest ] && run lambda sh -c 'cd lambdatest && go vet ./... && go test -race ./...'
run fuzz go test . -run XXX -fuzz FuzzLines -fuzztime 5s
wait
[ ! -e "$t/failed" ] && echo ok
