#!/bin/sh
# Run a suite that needs a server, hermetically: MinIO and the builder image in
# Docker, on a private network with no way out, torn down afterwards whether
# the suite passed or not. `make e2e` and `make test-integration` build the
# image and call this.
#
#   ./e2e/run.sh e2e [-run TestCreateFolder]
#   ./e2e/run.sh integration
#
# Needs Docker with the Compose v2 plugin (`docker compose`). To drive a MinIO
# you already have instead, skip Docker and run the suite directly (the
# end-to-end one needs tmux):
#
#   S3DUCK_TEST_ENDPOINT=http://localhost:9000 \
#       go test -tags e2e -count=1 -v ./e2e/
#
# S3DUCK_E2E_BINARY points that at a prebuilt binary instead of building the
# working tree — a release build, or an older commit to show a scenario
# catches the bug it was written for.
set -eu

suite="${1:-e2e}"
[ "$#" -gt 0 ] && shift

case "$suite" in
    e2e) set -- sh e2e/shards.sh "$@" ;;
    # The race detector sees here what the unit tests cannot: the SDK's own
    # goroutines, against a server.
    integration) set -- go test -race -tags integration -count=1 ./... ;;
    *)
        echo "usage: $0 e2e|integration" >&2
        exit 2
        ;;
esac

if ! docker compose version >/dev/null 2>&1; then
    echo "docker compose is required (Docker Compose v2)." >&2
    exit 1
fi

# A project name per run, so the two suites (and two checkouts) can run at once.
compose() {
    docker compose -p "s3duck-tui-$suite-$$" -f "$(dirname "$0")/docker-compose.yml" "$@"
}
cleanup() {
    status=$?
    [ "$status" -eq 0 ] || compose logs --no-color --tail 40 minio >&2 || true
    compose down -v --remove-orphans >/dev/null 2>&1 || true
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

compose run --rm --user "$(id -u):$(id -g)" runner "$@"
