#!/usr/bin/env bash
# Buys one ticket through the Ingress, as a new user, and checks that the email arrives.
#   deploy/k8s/smoke.sh          needs curl and jq
set -euo pipefail

APP=${APP:-http://localhost:8088}
MAIL=${MAIL:-http://mailpit.localhost:8088}
EVENT=00000000-0000-0000-0000-000000000001

uuid() { cat /proc/sys/kernel/random/uuid; }
fail() { echo "FAIL: $*" >&2; exit 1; }
# api METHOD PATH [JSON] [curl options...]: prints the body, fails on an HTTP error.
api() {
  local method=$1 path=$2 body=${3:-}; shift; shift; shift || true
  curl -sS --fail-with-body --max-time 15 -X "$method" "$APP$path" -H 'Content-Type: application/json' \
    ${TOKEN:+-H "Authorization: Bearer $TOKEN"} ${body:+-d "$body"} "$@" || fail "$method $path"
}

name=smoke$RANDOM$RANDOM
email=$name@example.test
login=$(jq -n --arg e "$email" '{email: $e, password: "correct-horse-battery"}')

api POST /api/v1/auth/register "$(jq --arg n "$name" '. + {username: $n}' <<<"$login")" >/dev/null
TOKEN=$(api POST /api/v1/auth/login "$login" | jq -r .access_token)
[ -n "$TOKEN" ] && [ "$TOKEN" != null ] || fail "no token"
echo "ok  registered and logged in"

free=$(api GET "/api/v1/events/$EVENT/availability")
seat=$(jq -r '[.seats[] | select(.available) | .seat_id] | first // empty' <<<"$free")
[ -n "$seat" ] || fail "no free seat: ${free:0:200}"

hold=$(api POST /api/v1/holds "{\"event_id\":\"$EVENT\",\"seat_ids\":[\"$seat\"]}" -H "Idempotency-Key: $(uuid)" | jq -r .hold_id)
booking=$(api POST /api/v1/bookings "{\"hold_id\":\"$hold\"}" -H "Idempotency-Key: $(uuid)" | jq -r .booking_id)
echo "ok  booked, waiting for payment: $booking"

api POST "/dev/bookings/$booking/pay" '{}' >/dev/null
for _ in $(seq 40); do
  status=$(api GET "/api/v1/bookings/$booking" | jq -r .status)
  [ "$status" = CONFIRMED ] && break
  sleep 0.5
done
[ "$status" = CONFIRMED ] || fail "booking is $status, not CONFIRMED"
echo "ok  paid and confirmed"

for _ in $(seq 40); do
  mails=$(curl -sS --max-time 5 --get "$MAIL/api/v1/search" --data-urlencode "query=to:$email" | jq '.messages | length')
  [ "$mails" -ge 1 ] && { echo "ok  email sent to $email"; exit 0; }
  sleep 0.5
done
fail "no email for $email"
