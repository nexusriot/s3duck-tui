#!/bin/sh
# Run the end-to-end suite in the runner container: compile it and the binary
# under test once, then split the tests over E2E_SHARDS processes. Every test
# has its own bucket, HOME and tmux server, so they share nothing but MinIO.
#
#   e2e/shards.sh [go test flags, e.g. -run Undo]
set -eu

shards="${E2E_SHARDS:-4}"
out="$(mktemp -d)"
go test -tags e2e -c -o "$out/e2e.test" ./e2e/
if [ -z "${S3DUCK_E2E_BINARY:-}" ]; then
    go build -buildvcs=false -o "$out/s3duck-tui" ./cmd/s3duck-tui
    export S3DUCK_E2E_BINARY="$out/s3duck-tui"
fi

# With flags of the caller's own the selection is theirs: one process.
if [ "$#" -gt 0 ]; then
    cd e2e
    exec "$out/e2e.test" -test.v "-test.${1#-}" "${2:-}"
fi

cd e2e
"$out/e2e.test" -test.list . | grep '^Test' >"$out/tests"
i=0
pids=""
while [ "$i" -lt "$shards" ]; do
    names="$(awk -v n="$shards" -v i="$i" 'NR % n == i' "$out/tests" | paste -sd'|' -)"
    if [ -n "$names" ]; then
        "$out/e2e.test" -test.v -test.run "^($names)\$" >"$out/$i.log" 2>&1 &
        pids="$pids $!"
    fi
    i=$((i + 1))
done

status=0
for p in $pids; do
    wait "$p" || status=1
done
# A passing test is one line; a failing shard is shown whole.
for log in "$out"/*.log; do
    if tail -1 "$log" | grep -q '^PASS'; then
        grep '^--- ' "$log" || true
    else
        cat "$log"
    fi
done
echo "$(cat "$out"/*.log | grep -c '^--- PASS') passed, $(cat "$out"/*.log | grep -c '^--- FAIL') failed, $(wc -l <"$out/tests") in all"
exit "$status"
