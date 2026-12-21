# ADR: The purchase saga (orchestration by booking)

## Context

Buying a ticket touches three services, each with its own database:

1. **inventory** holds the seats (`POST /holds`, 10 minutes, seats kept for 12).
2. **payment** takes the money through Stripe.
3. **inventory** turns the hold into booked seats (`ConfirmHold`).

There is no transaction across three databases. So we use a saga: a chain of local steps, and if a later step fails, we run "undo" steps (compensations) for the earlier ones: release the seats, cancel the payment, refund the money.

Think of a wedding planner. The planner books the hall, then the band, then the cake. If the cake shop says no, the planner calls the hall and the band to cancel. Nobody else has to know the whole plan.

The question is: who runs the steps?

## Options

**A. Orchestration.** One service (the planner) holds the state of each purchase and tells the others what to do, step by step.

**B. Choreography.** No planner. Each service listens to the others' events and does its part: payment hears `SeatsHeld` and creates a payment, inventory hears `PaymentSucceeded` and books the seats, and so on.

| | Orchestration | Choreography |
|---|---|---|
| Where is the flow? | In one place: booking's code | Spread over every service's consumers |
| "What state is order b1 in?" | One row in booking's DB | Piece it together from several services |
| Timeouts (10-minute expiry) | One timer in one place | Every service needs its own, or one service ends up as the planner anyway |
| Coupling | Booking knows the other APIs | Services only know event shapes |
| Adding a new listener | Change booking | Just subscribe to the topic |
| Risk | Booking is a central piece to keep healthy | Cyclic event chains, hard to debug |

Choreography wins when the flow is short, has no real compensation, and new services often want to join in. A good example here: **notification** just listens to `BookingConfirmed`. Nobody waits for the email, so there is nothing to orchestrate.

## Decision

**Orchestration, with the booking service as the orchestrator.** The API design already points this way: booking calls inventory (`GetHold`, `ConfirmHold`) and payment (`CreatePayment`, `CancelPayment`, `RefundPayment`) over gRPC, and reacts to `payment.events`.

Side effects that nobody waits for (emails, catalog counts, analytics) stay choreographed: they just read the events.

## How it works

### Booking states

```mermaid
stateDiagram-v2
    [*] --> PENDING_PAYMENT: POST /bookings
    PENDING_PAYMENT --> CONFIRMED: paid + ConfirmHold = CONFIRMED
    PENDING_PAYMENT --> EXPIRED: 10 min, CancelPayment = CANCELLED
    PENDING_PAYMENT --> CANCELLED: user cancels, or hold released / seats lost
    CONFIRMED --> CANCELLED: user cancels (refund starts)
    CANCELLED --> REFUNDED: PaymentRefunded
    CONFIRMED --> [*]
    EXPIRED --> [*]
    REFUNDED --> [*]
```

| Trigger | From | Booking does | To |
|---|---|---|---|
| `POST /bookings` | – | `GetHold` (owner, not expired), save booking, `CreatePayment` | `PENDING_PAYMENT` |
| `PaymentSucceeded` | `PENDING_PAYMENT` | `ConfirmHold` → `CONFIRMED` | `CONFIRMED` |
| `PaymentSucceeded` | `PENDING_PAYMENT` | `ConfirmHold` → `SEATS_LOST`: `RefundPayment`, email | `CANCELLED` |
| `PaymentFailed` | `PENDING_PAYMENT` | Nothing. The user may try another card until the timer ends (a choice) | stays |
| 10-minute timer | `PENDING_PAYMENT` | `CancelPayment` → `CANCELLED`: release seats | `EXPIRED` |
| 10-minute timer | `PENDING_PAYMENT` | `CancelPayment` → `ALREADY_PAID`: carry on as paid (`ConfirmHold`) | `CONFIRMED` / `CANCELLED` |
| User cancel, not paid | `PENDING_PAYMENT` | `CancelPayment`, release seats (if `ALREADY_PAID`, treat as paid) | `CANCELLED` |
| User cancel, paid | `CONFIRMED` | Release seats, `RefundPayment` | `CANCELLED` |
| `PaymentRefunded` | `CANCELLED` | Nothing else | `REFUNDED` |

"Release seats" depends on whether the seats were booked:

- **Not paid yet** (the hold is still `ACTIVE`): booking calls inventory's `ReleaseHold(hold_id, user_id)`, a sync call that is safe to repeat. The seats are free at once. If the call fails, the re-driver tries again; inventory's sweeper frees the seats at 12 minutes anyway.
- **Paid** (the hold is `CONFIRMED`, the seats are `BOOKED`): `ReleaseHold` refuses a confirmed hold on purpose. Booking writes `BookingCancelled` to its outbox instead, and inventory frees the tickets with `ReleaseBookedTickets` when it reads the event. This comes with refunds in Phase 2.

### Commands vs events

- **Commands** (booking → others) are sync gRPC: the planner needs the answer to choose the next step. Each call has a short timeout (choice: about 2 seconds) and is retried with backoff.
- **Results that take time** come back as events: `PaymentSucceeded`, `PaymentFailed`, `PaymentRefunded` on `payment.events`. Booking never waits on Stripe.

### Every step is safe to repeat

Retries and Kafka's at-least-once delivery mean every step can run twice. So:

- `POST /bookings` uses the `Idempotency-Key`. Same key → same booking, no second payment.
- `CreatePayment`, `CancelPayment`, `RefundPayment` are keyed by `booking_id`. A second call returns the first result.
- `ConfirmHold(hold_id, booking_id)` on an already confirmed hold returns `CONFIRMED` again.
- Releasing seats twice (`ReleaseHold` or `DELETE /holds` twice, `BookingCancelled` read twice) changes nothing the second time.
- Booking's consumer saves each `event_id` in `processed_messages` and skips ones it has seen.
- Every status change is a compare-and-set: `UPDATE booking SET status = $new WHERE id = $id AND status = $expected`. If 0 rows change, someone else already moved it. Do nothing.

### Where the state lives, and crash recovery

The saga state is the `booking` row in booking's own database. Every transition is one local transaction: update the status, insert the `outbox` row, and (if an event caused it) insert into `processed_messages`. Then the relay publishes the outbox to Kafka.

gRPC calls cannot be inside that transaction. So the rule is: **call first, then record.** If booking crashes after the call but before the commit, the step simply runs again, which is safe because every call is idempotent.

A **re-driver** goroutine (like the hold sweeper, every few seconds, `FOR UPDATE SKIP LOCKED`) picks up work that was left half done:

- `PENDING_PAYMENT` past `expires_at` → run the 10-minute timer step.
- `CANCELLED` and paid, with no refund yet → call `RefundPayment` again.

It also runs once on startup. This needs a few extra booking columns (choice: `expires_at`, `paid_at`, `updated_at`) on top of the data model.

**Phase 2 exit test** (kill payment mid-purchase): booking's calls time out and are retried. The booking stays `PENDING_PAYMENT`, which is a real, known state, not limbo. At 10 minutes the timer keeps calling `CancelPayment` until payment is back, then ends as `EXPIRED` (seats released) or `CONFIRMED`. If the payment result arrives after 12 minutes, `ConfirmHold` decides: `CONFIRMED`, or `SEATS_LOST` → refund and email (see "Late payments" in the API design).

The timer is also a safety net for a lost `PaymentSucceeded`: `CancelPayment` answers `ALREADY_PAID`, so the booking is still confirmed.

### Closing the "hold used" gap

Inventory only learns that a hold belongs to a booking at `ConfirmHold`. Before that, a user could call `DELETE /holds/{id}` (or the hold could expire) while the booking is still `PENDING_PAYMENT`.

How the saga closes it:

- Inventory already publishes `HoldReleased` when a hold is deleted, next to `HoldExpired`.
- Booking reads `HoldReleased` / `HoldExpired`. For a `PENDING_PAYMENT` booking it calls `CancelPayment`: `CANCELLED` → booking `CANCELLED`; `ALREADY_PAID` → `ConfirmHold`, which confirms if the seats are still free, or gives `SEATS_LOST` → refund.
- Even without that event, `ConfirmHold` is the final check, so a seat is never sold twice. The event just ends the booking sooner.

## Consequences

**Easier**

- The whole purchase flow is in one service. One row answers "where is my order?", which is exactly what `GET /bookings/{id}` needs.
- One timer and one re-driver handle expiry, late payments and crashes.
- Inventory and payment stay simple: they answer commands and publish facts.

**Harder**

- Booking is on the critical path. If it is down, no purchases start (but no money is lost: the state is in its DB and the re-driver catches up).
- Booking depends on the inventory and payment gRPC APIs. Changing them means changing booking.
- Each step needs care: timeout, retry, idempotency key, compare-and-set.

**To build in Phase 2**

1. Booking service: tables `booking`, `booking_item`, `outbox`, `processed_messages`; `POST /bookings`, `GET`, cancel.
2. gRPC: inventory `GetHold`, `ConfirmHold`; payment `CreatePayment`, `CancelPayment`, `RefundPayment`.
3. Outbox relay to Kafka, and the booking consumer for `payment.events` and `inventory.events`.
4. Inventory: consume `BookingCancelled` to free the seats of a paid booking (`ReleaseBookedTickets`).
5. The re-driver goroutine, and the exit test: kill payment, then check every booking ends in a final state.
