#!/usr/bin/env bash
# Phase 2 exit test: buy tickets while payment, booking and inventory are killed and
# restarted, then wait for the system to settle and check the invariants in Postgres.
#
#   docker compose --profile app up -d --build     # from the repo root, first
#   loadtest/chaos/run.sh                          # defaults below
#   PURCHASES=500 KILL=booking,redpanda loadtest/chaos/run.sh
#
# Exit code: 0 every invariant holds, 1 an invariant is broken (report printed), 2 setup error.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
compose_file="$root/docker-compose.yml"

PURCHASES="${PURCHASES:-200}"
CONCURRENCY="${CONCURRENCY:-20}"
KILL="${KILL:-payment,booking,inventory}"     # compose services to kill; empty = no chaos
KILL_EVERY="${KILL_EVERY:-15s}"
SETTLE="${SETTLE:-15m}"                       # holds last 10 min, the sweeper frees them at 12
OUT="${OUT:-$(mktemp -d -t chaos.XXXXXX)}"

for svc in inventory booking; do
  if [ -z "$(docker compose -f "$compose_file" --profile app ps -q --status running "$svc")" ]; then
    echo "service '$svc' is not running. Start the stack first:" >&2
    echo "  docker compose --profile app up -d --build" >&2
    exit 2
  fi
done

bin="$OUT/chaos"
(cd "$here" && go build -o "$bin" .)

echo "== run: $PURCHASES purchases, killing [${KILL:-nothing}] about every $KILL_EVERY (output in $OUT)"
"$bin" run \
  -compose-file "$compose_file" \
  -purchases "$PURCHASES" -concurrency "$CONCURRENCY" \
  -kill "$KILL" -kill-every "$KILL_EVERY" \
  -expect-out "$OUT/expectations.jsonl" -event-out "$OUT/event" \
  "$@"

echo
echo "== settle: re-checking every 10s for up to $SETTLE"
set +e
"$bin" check -event "$(cat "$OUT/event")" -expect "$OUT/expectations.jsonl" -wait "$SETTLE" | tee "$OUT/report.txt"
code="${PIPESTATUS[0]}"
set -e
echo "report: $OUT/report.txt"
exit "$code"
