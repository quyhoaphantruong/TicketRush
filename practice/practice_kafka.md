# Kafka practice: TicketRush

Hands-on exercises on the Kafka setup of this repo. Each one has three parts:

- **Do**: the commands to run.
- **Predict**: write your answer down *before* you run anything. This is the part that teaches you.
- **Check**: how to see what really happened. The expected answer is folded under "Answer".

Read [`docs/adr/kafka.md`](../docs/adr/kafka.md) first. It explains every choice the exercises poke at.

## The setup you are working with

| Piece | Where |
|---|---|
| Broker | Redpanda. `redpanda:9092` inside compose, `localhost:19092` from your machine |
| Web UI | Redpanda Console: http://localhost:8090 (topics, messages, consumer groups, lag) |
| CLI | `rpk`, run inside the Redpanda container |
| Topics | `inventory.events`, `booking.events`, `payment.events`, each with a `.dlq`. 3 partitions, replication 1 |
| Message | Value = JSON envelope `{event_id, event_type, aggregate_id, occurred_at, payload}`, key = `aggregate_id` (inventory: the hold ID; booking: the booking ID), header `event_type` |
| Producer side | `pkg/outbox`: every 500 ms, up to 100 rows `FOR UPDATE SKIP LOCKED` → produce → `published_at = now()`, all in one transaction; a batch gives up after 10 s (`ProduceTimeout`); published rows are deleted after 24 h |
| Consumer side | `pkg/consume`: manual commits after the handler succeeds. 5 tries with backoff 200 ms doubling (200, 400, 800, 1600 ms), then `<topic>.dlq` with headers `dlq_error`, `dlq_source`, `dlq_tries`. An unreadable envelope goes straight to the DLQ. A new group starts at the **beginning** of the topic |
| Groups | `inventory` reads `booking.events`; `booking` reads `payment.events` + `inventory.events`; `notification` reads `booking.events` |
| Dedupe | `processed_messages(message_id)` in each consumer's database, keyed by `event_id` |

### Start the stack

```bash
# Fake payments: these exercises pay through booking's dev endpoint, not Stripe.
# (payment itself still needs Stripe test keys in .env to start; it isn't used here.)
export DEV_FAKE_PAYMENTS=true
docker compose --profile app up -d --build     # pulls images the first time
docker compose ps                              # redpanda-topics should be "exited (0)"
```

### Helpers (paste into your shell, from the repo root)

```bash
alias rpk='docker compose exec -T redpanda rpk'
q() { docker compose exec -T postgres psql -U ticketrush -d "$1" -tAc "$2"; }   # q booking "select 1"

EV=00000000-0000-0000-0000-000000000001          # the seeded event
newid() { cat /proc/sys/kernel/random/uuid; }

# One user per purchase: inventory allows one active hold per user and event.
free_seat() { curl -s localhost:8080/api/v1/events/$EV/availability | jq -r '[.seats[]|select(.available)][0].seat_id'; }
buy() {   # prints "<user> <hold> <booking>"
  local u=$(newid) s=$(free_seat) h b
  h=$(curl -s -X POST localhost:8080/api/v1/holds -H "X-User-ID: $u" -H "Idempotency-Key: $(newid)" \
        -H 'Content-Type: application/json' -d "{\"event_id\":\"$EV\",\"seat_ids\":[\"$s\"]}" | jq -r .hold_id)
  b=$(curl -s -X POST localhost:8082/api/v1/bookings -H "X-User-ID: $u" -H "Idempotency-Key: $(newid)" \
        -H 'Content-Type: application/json' -d "{\"hold_id\":\"$h\"}" | jq -r .booking_id)
  echo "$u $h $b"
}
pay()    { curl -s -X POST localhost:8082/dev/bookings/$2/pay      -H "X-User-ID: $1" | jq -c .; }  # pay <user> <booking>
cancel() { curl -s -X POST localhost:8082/api/v1/bookings/$2/cancel -H "X-User-ID: $1" | jq -c .; }
status() { curl -s localhost:8082/api/v1/bookings/$2 -H "X-User-ID: $1" | jq -r .status; }

# Show messages compactly: partition/offset, key, event type, event_id.
peek() { rpk topic consume "$1" -o start -n "${2:-20}" | jq -c '{p:.partition,o:.offset,k:.key,t:(.value|fromjson|.event_type),id:(.value|fromjson|.event_id)}'; }
```

`pay` uses the dev endpoint, so booking must run with `DEV_FAKE_PAYMENTS=true` (compose defaults it to `false`; the export above turns it on). With fake payments, no `payment.events` are produced: the fake answers inside booking. To see real `payment.events`, put Stripe test keys in `.env`, leave `DEV_FAKE_PAYMENTS` unset and pay in the web UI with card 4242 4242 4242 4242.

---

## 1. Delivery and duplicates

### 1.1 Follow one purchase through Kafka

**Do**
```bash
read U H B < <(buy); pay $U $B; sleep 2
peek inventory.events 50 | grep -e "$H"
peek booking.events 50   | grep -e "$B"
```

**Predict**
1. Which event types appear on `inventory.events` for this hold, and in what order?
2. Which ones appear on `booking.events`?
3. How long after `pay` returns does the booking event reach Kafka, at most?

**Check**: compare with the output above, and in Console open the topic and search for the booking ID.
Then look at the outbox rows: `q booking "select event_type, published_at - created_at from outbox order by created_at desc limit 3"`.

<details><summary>Answer</summary>

1. `SeatsHeld`, then `SeatsBooked`, both keyed by the hold ID.
2. `BookingConfirmed`, keyed by the booking ID.
3. About one relay interval, 500 ms, plus the produce time. `published_at - created_at` shows it.

The service never talks to Kafka inside the request: it writes the event to `outbox` in the same transaction as the change. The relay sends it later.
</details>

### 1.2 Send the same message twice by hand

**Do**: take a real `HoldReleased` from `inventory.events` and produce it again, with the same key and value.
```bash
read U H B < <(buy)
curl -s -X DELETE localhost:8080/api/v1/holds/$H -H "X-User-ID: $U" -o /dev/null -w '%{http_code}\n'
sleep 2; status $U $B                                  # CANCELLED
MSG=$(rpk topic consume inventory.events -o start -n 500 | jq -c "select(.key==\"$H\" and (.value|fromjson|.event_type)==\"HoldReleased\")" | tail -1)
echo "$MSG" | jq -r .value | rpk topic produce inventory.events -k "$H" -H event_type:HoldReleased
```

**Predict**
1. Does booking handle the second copy? Does the booking change, or does it log an error?
2. How many rows in booking's `processed_messages` have this `event_id`?
3. Does the `booking` group's committed offset move past the duplicate?

**Check**
```bash
ID=$(echo "$MSG" | jq -r '.value|fromjson|.event_id')
q booking "select count(*) from processed_messages where message_id = '$ID'"
status $U $B
rpk group describe booking        # LAG should be 0 again
docker compose logs booking --since 1m | grep -i -e error -e "$ID"
```

<details><summary>Answer</summary>

1. It is skipped. `HandleEvent` finds the `event_id` in `processed_messages` and returns nil, so the booking stays `CANCELLED` and nothing is logged as an error.
2. Exactly 1.
3. Yes: a skipped message counts as handled and is committed.

Kafka gives *at-least-once* delivery. *Exactly-once effect* comes from your database: the dedupe row is written in the same transaction as the change.
</details>

### 1.3 Replay a whole topic

**Do**: stop booking, rewind its group to the start of `inventory.events`, start it again.
```bash
before=$(q booking "select status, count(*) from bookings group by 1 order by 1")
docker compose stop booking
rpk group seek booking --to start --topics inventory.events
rpk group describe booking                 # look at LAG on inventory.events
docker compose start booking; sleep 10
after=$(q booking "select status, count(*) from bookings group by 1 order by 1")
diff <(echo "$before") <(echo "$after") && echo "no change"
```

**Predict**: what is the lag before the restart? Do any bookings change status? How many new rows appear in `processed_messages`?

**Check**: `rpk group describe booking` after the restart (lag back to 0), the `diff`, and `q booking "select count(*) from processed_messages"` before and after.

<details><summary>Answer</summary>

The lag equals every message on `inventory.events`. No status changes.

There are 0 new `processed_messages` rows:
- `SeatsHeld` and `SeatsBooked` are skipped by booking's handler (`internal/eventsin`) before `HandleEvent`, so they are never recorded;
- every `HoldReleased` and `HoldExpired` is already recorded.

`rpk group seek` only works while the group has no members. That is why booking is stopped first.
</details>

### 1.4 Where can a duplicate come from?

**Do**: read `pkg/outbox/relay.go` (`PublishBatch`) and `pkg/consume/consumer.go` (`PollOnce`, `process`). No commands.

**Predict**: list every point where a crash or a timeout makes the *same* event reach a consumer twice. For each one, say which line of code makes it harmless.

**Check**: compare with the answer, then prove one of them in 5.2.

<details><summary>Answer</summary>

- **The relay crashes after Kafka acked but before `published_at` was committed.** The transaction rolls back, and the rows are sent again next tick.
- **`ProduceTimeout` fires, but the records still get through.** The relay rolls back and sends them again.
- **A consumer crashes after the handler but before the offset commit**, or during a rebalance. Kafka delivers the records again.
- **A message is replayed from the DLQ.**

All of them carry the same `event_id`, because the envelope is built when the outbox row is written, not when it is sent. `TryMarkProcessed` / `IsProcessed` makes the second copy a no-op.

The idempotent producer only removes duplicates from the producer's own retries *within one client session*. It does nothing for the cases above.
</details>

---

## 2. Ordering and partitions

### 2.1 Same key, same partition

**Do**: make three purchases, pay one, cancel it.
```bash
for i in 1 2 3; do buy; done > /tmp/buys.txt
read U H B < /tmp/buys.txt; pay $U $B; cancel $U $B; sleep 2
peek booking.events 200 | grep -e "$B"
peek inventory.events 200 | jq -s 'group_by(.k)[] | {k:.[0].k, partitions:(map(.p)|unique)}' -c | head
```

**Predict**
1. On how many partitions do the events of booking `$B` land?
2. Can two different bookings' events land on different partitions?
3. Is the order of `BookingConfirmed` then `BookingCancelled` guaranteed for the consumer?

**Check**: the `peek` output. The `group_by` line should show exactly one partition per key.

<details><summary>Answer</summary>

1. One. The key is the booking ID, and the partitioner hashes the key.
2. Yes. Kafka orders messages *per partition*, not per topic.
3. Yes, within one consumer group. The relay sends rows in `created_at` order in one batch, the producer keeps per-partition order, and a partition is read by one group member at a time.

There is no order between topics. For example, `HoldReleased` on `inventory.events` and `PaymentSucceeded` on `payment.events` for the same purchase can arrive in either order. The saga copes with that through compare-and-set status updates (`docs/adr/saga.md`).
</details>

### 2.2 What adding partitions does to keys

**Do**: use a **scratch topic**. Never do this on the real ones: partitions can be added but never removed.
```bash
rpk topic create scratch.ordering -p 3
for k in a b c d e f g h; do echo "v1-$k" | rpk topic produce scratch.ordering -k $k; done
rpk topic add-partitions scratch.ordering -n 3        # now 6
for k in a b c d e f g h; do echo "v2-$k" | rpk topic produce scratch.ordering -k $k; done
rpk topic consume scratch.ordering -o start -n 16 | jq -r '"\(.key) p\(.partition) \(.value)"' | sort
```

**Predict**: how many of the 8 keys end up on a different partition after the change? What would that do to a booking that has `BookingConfirmed` before the change and `BookingCancelled` after it?

**Check**: the sorted output. Compare `v1-x` and `v2-x` for each key.

<details><summary>Answer</summary>

Usually about half of the keys move, since the partition is `hash(key) % partitions`.

For a booking that moved, the two events sit on different partitions. A consumer can then see `BookingCancelled` before `BookingConfirmed`.

So pick the partition count up front (we use 3). If you must grow it, drain the topic first, or create a new topic and migrate.

Clean up with `rpk topic delete scratch.ordering`.
</details>

### 2.3 Why the relay is safe with several instances

**Do**: read the `SELECT … FOR UPDATE SKIP LOCKED` in `pkg/outbox/relay.go` and the test `TestPublish_ConcurrentRelaysSendEachRowOnce` in `pkg/outbox/relay_test.go`. Run it:
```bash
cd pkg && go test -p 1 -run Concurrent -v ./outbox
```

**Predict**: with two booking replicas, can rows for the same booking be sent by two relays at once, out of order?

<details><summary>Answer</summary>

Each relay can only send each row once, because `SKIP LOCKED` hands it to one transaction. But two relays can take *different rows of the same booking* in parallel batches (rows 1–100 and 101–200), so their order is not strictly guaranteed with several relays.

Today that is fine: a booking writes at most a few events, seconds apart, so they almost always fall in the same batch. The consumers also don't depend on the order between different event types; they use status compare-and-set.

For a stronger guarantee, run one relay (leader election), or lock per `aggregate_id`.
</details>

---

## 3. Consumer groups and lag

### 3.1 Watch lag build up and drain

**Do**
```bash
docker compose stop notification
for i in $(seq 1 10); do read U H B < <(buy); pay $U $B; done
rpk group describe notification
docker compose start notification; sleep 5
rpk group describe notification
```
Also open Console → Consumer Groups → `notification` while you do this.

**Predict**: the lag per partition before the restart (the sum, and roughly how it is spread). How many emails arrive in Mailpit (http://localhost:8025) after the restart?

**Check**: the two `describe` outputs and the Mailpit inbox.

<details><summary>Answer</summary>

The total lag is 10 `BookingConfirmed` messages, spread over the 3 partitions by booking ID hash, so not exactly even. After the restart the lag drains to 0 and 10 emails arrive.

Lag is "log end offset minus committed offset". A stopped consumer loses nothing: Kafka keeps the messages for the topic's retention time. Check that with `rpk topic describe booking.events -c | grep retention`.
</details>

### 3.2 Two groups, one topic

**Do**: `booking.events` has two groups, `inventory` and `notification`. Stop only inventory, then cancel a paid booking.
```bash
read U H B < <(buy); pay $U $B
docker compose stop inventory
cancel $U $B; sleep 3
rpk group describe inventory; rpk group describe notification
docker compose start inventory; sleep 5
```

**Predict**
1. Is the cancellation email sent while inventory is down?
2. Is the seat freed while inventory is down?
3. When inventory comes back, does notification send the email again?

**Check**: Mailpit, `curl -s localhost:8080/api/v1/events/$EV/availability` after the restart, and both groups' lag.

<details><summary>Answer</summary>

1. Yes: each group has its own offsets, and notification is unaffected.
2. No, the seat is freed only after inventory restarts and catches up.
3. No email is sent again.

This is the difference between a consumer *group* (a queue: members share partitions) and different groups (a pub/sub fan-out: each group gets every message).
</details>

### 3.3 More consumers than partitions

**Do**: on a scratch topic, open 4 terminals and run the same group in each.
```bash
rpk topic create scratch.groups -p 3
# in 4 terminals:
docker compose exec redpanda rpk topic consume scratch.groups -g scratch-group -f '%p %v\n'
# in a 5th:
for i in $(seq 1 30); do echo "m$i" | rpk topic produce scratch.groups -k "k$i"; done
rpk group describe scratch-group
```

**Predict**: how many terminals print messages? What happens when you stop (Ctrl-C) one that does?

**Check**: `rpk group describe scratch-group` shows which member owns which partition.

<details><summary>Answer</summary>

Three terminals print messages; the fourth stays idle. A partition goes to at most one member of a group, so scaling past the partition count adds nothing.

When you stop an active member, a rebalance gives its partition to the idle one. Messages it had read but not committed come again.

Our consumer uses `BlockRebalanceOnPoll`: a rebalance waits until the current batch is handled and committed, which keeps these repeats small.

Clean up with `rpk topic delete scratch.groups`.
</details>

### 3.4 A brand-new group starts at the beginning

**Do**: read `ClientOptions` in `pkg/consume/consumer.go` (`ConsumeResetOffset(...AtStart())`). Then:
```bash
docker compose stop notification
rpk group delete notification
docker compose start notification; sleep 10
```

**Predict**: what lands in Mailpit?

**Check**: the Mailpit inbox and `q notification "select count(*) from processed_messages"`.

<details><summary>Answer</summary>

No new emails. The group's offsets are gone, so it reads `booking.events` from the start (as far as retention reaches), but every `event_id` is already in notification's `processed_messages`.

Now picture the same thing with a *fresh database* as well, for example in a new environment: every customer gets every old email again.

`AtStart` is the safe choice for a service like inventory, where missing an event loses a seat. For notification you might prefer `AtEnd` for a brand-new group. That is a real design decision, so write down which you would pick and why.
</details>

---

## 4. Poison messages and the DLQ

Keep a terminal open on the dead-letter topic:
```bash
docker compose exec redpanda rpk topic consume payment.events.dlq -f '%k %v\nheaders: %h{%k=%v; }\n\n'
```

### 4.1 Not even JSON

**Do**
```bash
echo 'this is not json' | rpk topic produce payment.events -k $(newid)
```

**Predict**: how many times does booking try it? How long until it reaches the DLQ? Which headers does the DLQ copy carry?

**Check**: the DLQ terminal, plus `docker compose logs booking --since 1m`.

<details><summary>Answer</summary>

There are no retries: it reaches the DLQ almost at once. An envelope that can't be decoded never gets better, so `process` sends it straight on.

The headers are `dlq_error` (the decode error), `dlq_source` (`payment.events/<partition>/<offset>`) and `dlq_tries`. The offset is then committed and the partition moves on.
</details>

### 4.2 Valid envelope, bad content

**Do**: a `PaymentFailed` with no `booking_id`. The envelope is fine; booking's handler (`internal/eventsin`) rejects it.
```bash
K=$(newid)
jq -nc --arg id "$(newid)" --arg k "$K" '{event_id:$id,event_type:"PaymentFailed",aggregate_id:$k,occurred_at:(now|todate),payload:{}}' \
  | rpk topic produce payment.events -k "$K" -H event_type:PaymentFailed
```

**Predict**: how many tries? Roughly how many seconds until the DLQ? What is `dlq_tries`?

**Check**: the DLQ terminal and booking's logs: one "handle message failed, retrying" warning per try, then "giving up on message" and "message sent to DLQ".

<details><summary>Answer</summary>

5 tries, with waits of 200 + 400 + 800 + 1600 ms between them, so about 3 seconds, then the DLQ with `dlq_tries: 5`.

Notice the retries were wasted: a missing field never fixes itself. An improvement worth trying is a "permanent error" type that the handler can return to skip the retries.
</details>

### 4.3 Head-of-line blocking

**Do**: produce the bad message from 4.2 and, straight after, a valid event with the **same key** (so the same partition). For example, use a real booking ID as the key for both, and make the second one a real `PaymentFailed` for that unpaid booking:
```bash
read U H B < <(buy)
bad=$(jq -nc --arg id "$(newid)" --arg k "$B" '{event_id:$id,event_type:"PaymentFailed",aggregate_id:$k,occurred_at:(now|todate),payload:{}}')
good=$(jq -nc --arg id "$(newid)" --arg k "$B" '{event_id:$id,event_type:"PaymentFailed",aggregate_id:$k,occurred_at:(now|todate),payload:{booking_id:$k}}')
echo "$bad"  | rpk topic produce payment.events -k "$B" -H event_type:PaymentFailed
echo "$good" | rpk topic produce payment.events -k "$B" -H event_type:PaymentFailed
docker compose logs -f booking --since 10s
```

**Predict**: when is the good message handled, compared with the bad one? Does a message on *another* partition wait too? (Read `PollOnce` before you answer.) What does a `PaymentFailed` do to a `PENDING_PAYMENT` booking (see `docs/adr/saga.md`)?

**Check**: log timestamps, and `status $U $B`.

<details><summary>Answer</summary>

The good message waits until the bad one has gone to the DLQ, about 3 s later.

`PollOnce` handles a fetched batch one record at a time, so during the retries the *other* partitions in that batch wait as well. That is the price of a simple, in-order consumer. Fixes include per-partition workers, or moving a failing message to a retry topic instead of blocking.

`PaymentFailed` doesn't cancel the booking. The user can try another card until the hold expires, so the status stays `PENDING_PAYMENT`.
</details>

### 4.4 Unknown event type

**Do**
```bash
K=$(newid)
jq -nc --arg id "$(newid)" --arg k "$K" '{event_id:$id,event_type:"PaymentDisputed",aggregate_id:$k,occurred_at:(now|todate),payload:{booking_id:$k}}' \
  | rpk topic produce payment.events -k "$K" -H event_type:PaymentDisputed
```

**Predict**: DLQ or not? Committed or not?

<details><summary>Answer</summary>

It is not sent to the DLQ and it is committed: unknown types are skipped on purpose (`docs/adr/kafka.md`). Producers can then add new event types before every consumer knows them.

The cost is that a typo in an event type is silently ignored. Find where you would add a metric or log to notice that.
</details>

### 4.5 Replay from the DLQ

**Do**: take the message from 4.2, "fix" it by adding a `booking_id` (use a real unpaid booking), and produce it back to `payment.events`. Then produce the fixed copy **again**.

**Predict**: what happens the second time?

**Check**: `q booking "select count(*) from processed_messages where message_id = '<event_id>'"`.

<details><summary>Answer</summary>

The first copy is handled. The second is a duplicate (same `event_id`) and is skipped.

That is why a DLQ replay tool can be a dumb "copy back" with no checks. Write the tool as a small Go program using `kgo`: read `<topic>.dlq`, filter by `dlq_error`, produce to `dlq_source`'s topic. It makes a good extra exercise.
</details>

---

## 5. Broker outages

### 5.1 Redpanda is down: the outbox absorbs it

**Do**
```bash
docker compose stop redpanda
for i in 1 2 3; do read U H B < <(buy); pay $U $B; done
q booking "select count(*) from outbox where published_at is null"
q inventory "select count(*) from outbox where published_at is null"
docker compose logs booking --since 30s | grep -c "publish outbox"
docker compose start redpanda; sleep 15
q booking "select count(*) from outbox where published_at is null"
```

**Predict**
1. Do the HTTP calls (`buy`, `pay`) still work while Redpanda is stopped?
2. How many unpublished rows are in each outbox?
3. What happens to them after the restart, and in what order?

**Check**: the commands above, then `peek booking.events 100 | tail`.

<details><summary>Answer</summary>

1. Yes. No request waits for Kafka; that is the whole point of the outbox.
2. Inventory has `SeatsHeld` + `SeatsBooked` for each purchase, so 6. Booking has one `BookingConfirmed` each, so 3.
3. After the restart both drain to 0, in `created_at` order.

Your saga steps that depend on events do wait, for example freeing seats after a paid cancellation (inventory consumes `booking.events`). Booking's re-driver doesn't depend on Kafka, so bookings still reach a final state.
</details>

### 5.2 Redpanda is frozen: the relay must not hold its transaction

A stopped broker refuses connections at once. A *frozen* one (a network partition or a GC pause) just doesn't answer, which is worse.

**Do**
```bash
read U H B < <(buy); pay $U $B
docker compose pause redpanda
cancel $U $B
for i in 1 2 3 4 5 6; do
  q booking "select coalesce(max(now()-xact_start)::text,'none') from pg_stat_activity where datname='booking' and state like 'idle in transaction%'"
  sleep 3
done
docker compose unpause redpanda; sleep 5
```

**Predict**: what is the longest open transaction you see? What would it be without `ProduceTimeout` (git: `0c73bd1`)? After unpausing, can the `BookingCancelled` appear on the topic **twice**?

**Check**
```bash
peek booking.events 500 | jq -r 'select(.k=="'$B'") | .id' | sort | uniq -c
```

<details><summary>Answer</summary>

The transaction never stays open much longer than 10 s, because each batch gives up and rolls back. Without the timeout, franz-go retries forever and the transaction holds its row locks for the whole outage.

A duplicate *can* appear. A batch that timed out on our side may still have reached the broker, and the next batch sends it again. The `uniq -c` count shows it. Both copies have the same `event_id`, so consumers skip the second.
</details>

### 5.3 Kill a consumer during a retry

**Do**: produce the bad message from 4.2, wait one second, then `docker compose kill booking`, then `docker compose start booking`.

**Predict**: is the bad message committed before the kill? After the restart, how many tries does it get?

<details><summary>Answer</summary>

It is not committed: `process` returns false on shutdown, and nothing past it is committed. After the restart it gets 5 *fresh* tries, then goes to the DLQ. The try counter lives in memory, not in Kafka.

Find the test that proves the "not committed" part: `TestShutdownDuringRetryDoesNotCommit` in `pkg/consume/consumer_test.go`.
</details>

### 5.4 Lose the broker's data

**Do** (destructive; only on your machine):
```bash
docker compose stop redpanda && docker compose rm -f redpanda && docker volume rm ticketrush_redpanda
docker compose up -d redpanda redpanda-topics
docker compose restart inventory booking notification
```

**Predict**: what happens to the services' committed offsets? Do the services read old events again? Is anything lost, given that published outbox rows are kept for 24 h?

<details><summary>Answer</summary>

The topics and the group offsets are gone, so the groups start "at the start" of the new, empty topics. Nothing is read again.

Events that were published but not yet consumed when the data was lost **are lost**. The outbox doesn't resend them, because `published_at` is set. The 24 h of published rows are a debugging aid, not a backup.

This is why production Kafka runs with replication factor 3 and `acks=all` (franz-go's default). Our dev setup has replication 1 to stay small.
</details>

---

## 6. Reading

### In this repo, in this order

1. `docs/adr/kafka.md`: topics, keys, delivery, DLQ.
2. `docs/adr/saga.md`: why events can come late, twice, or out of order, and how booking copes.
3. `pkg/outbox/relay.go` and `relay_test.go`.
4. `pkg/consume/consumer.go` and `consumer_test.go`. The tests run against `kfake`, an in-process Kafka: read how they check committed offsets with `kadm`.
5. `services/booking/internal/booking/events.go` (`HandleEvent`), `services/inventory/internal/bookingevents`, and `services/notification/internal/notify`. These are three consumers with three dedupe styles. Compare *when* each one writes to `processed_messages`, and what a crash at each line would do.

### Outside

- Kafka docs, "Message Delivery Semantics": https://kafka.apache.org/documentation/#semantics
- Transactional outbox pattern: https://microservices.io/patterns/data/transactional-outbox.html
- Idempotent consumer pattern: https://microservices.io/patterns/communication-style/idempotent-consumer.html
- franz-go `kgo` package docs: https://pkg.go.dev/github.com/twmb/franz-go/pkg/kgo (read `ConsumerGroup`, `BlockRebalanceOnPoll`, `DisableAutoCommit`)
- Redpanda `rpk` reference: https://docs.redpanda.com/current/reference/rpk/
- Martin Kleppmann, *Designing Data-Intensive Applications*, chapter 11 (stream processing): logs, consumer offsets, exactly-once.

### Questions to answer in your own words

1. Why is the outbox relay's "send, then mark published" at-least-once, and what would make it at-most-once?
2. Why does every consumer need `processed_messages` even though the producer is idempotent?
3. Why is the key the aggregate ID, and not the event ID or no key at all?
4. The consumer blocks a whole batch on one bad message. Name two designs that don't, and what each one costs.
5. When would you choose Kafka transactions (exactly-once read-process-write) over a dedupe table? Why can't they help when the side effect is a Postgres write or an email?
