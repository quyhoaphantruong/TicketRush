# API Design

Clients call REST through the gateway. Services call each other with gRPC. Base path: `/api/v1`.

| Endpoint | Service | Auth | Purpose |
|---|---|---|---|
| `POST /auth/register` | user | no | Create an account |
| `POST /auth/login` | user | no | Get a token |
| `GET /me` | user | yes | My username and email |
| `GET /events` | catalog | no | List events |
| `GET /events/{id}` | catalog | no | Event details |
| `GET /events/{id}/seats` | catalog | no | Seat layout (fixed, cached by the CDN) |
| `GET /events/{id}/availability` | inventory | no | Price and availability of each seat |
| `POST /holds` | inventory | yes | Hold seats for 10 minutes |
| `DELETE /holds/{id}` | inventory | yes | Release a hold early |
| `POST /bookings` | booking | yes | Turn a hold into an order and start payment |
| `GET /bookings` | booking | yes | My bookings |
| `GET /bookings/{id}` | booking | yes | Booking status |
| `POST /bookings/{id}/cancel` | booking | yes | Cancel, with a refund if already paid |
| `POST /webhooks/stripe` | payment | Stripe signature | Payment and refund results |

## Common rules

- **Auth:** `Authorization: Bearer <token>`. The user ID always comes from the token, never from the request body.
- **Prices:** always worked out by the server. Any price sent by the client is ignored.
- **Formats:** IDs are UUIDs, times are UTC (ISO 8601), money is in integer cents plus a currency.
- **Other users' data:** return 404, not 403, so we don't reveal that it exists.
- **Lists:** `?limit=20&cursor=...`. The response has `items` and `next_cursor` (null on the last page).

**Idempotency:** `POST /holds` and `POST /bookings` require an `Idempotency-Key: <uuid>` header.

- Same key, same body: return the original response and do nothing new.
- Same key, different body: `422 IDEMPOTENCY_KEY_REUSED`.

**Errors** all have the same shape:

```json
{ "code": "SEAT_TAKEN", "message": "Some seats are no longer available", "details": {} }
```

| Status | Meaning |
|---|---|
| 400 | Badly formed request, such as a missing field |
| 401 | Missing or invalid token (`UNAUTHORIZED`, from the gateway or a service) |
| 404 | Not found, or belongs to another user |
| 409 | Valid request, but it clashes with the current state |
| 422 | Idempotency key reused with a different body |
| 429 | Too many requests (`RATE_LIMITED`, from the gateway). Wait for `Retry-After` |
| 503 | Another service we depend on didn't answer. Safe to retry after `Retry-After` |

Endpoints below list only their own specific errors.

## User

### POST /auth/register

```json
{ "username": "hoa", "email": "hoa@example.com", "password": "..." }
```

`201` `{ "user_id": "..." }`

Rules: `username` is 3–32 letters, digits, `_` or `-`; `email` must look like an email; `password` is 8–72 bytes (bcrypt reads only the first 72). Username and email are unique, ignoring case.

Errors: `400 INVALID_INPUT`, `409 EMAIL_TAKEN`, `409 USERNAME_TAKEN`

### POST /auth/login

```json
{ "email": "hoa@example.com", "password": "..." }
```

`200` `{ "access_token": "...", "expires_in": 3600 }`

Errors: `401 INVALID_CREDENTIALS`. The message is the same for a wrong email and a wrong password.

The token is an Ed25519-signed JWT (`alg: EdDSA`): `sub` is the user ID, `iss` is `ticketrush-user`, `aud` is `ticketrush`. See [adr/auth.md](adr/auth.md).

### GET /me

`200` `{ "user_id": "...", "username": "hoa", "email": "hoa@example.com" }`

### The gateway

Clients only talk to the gateway (`:8000` locally). It:
- checks the token on routes marked "yes" above, and answers `401 UNAUTHORIZED` itself;
- deletes any `X-User-ID` the client sent, and sets it from the token's `sub`;
- rate limits: a per-minute limit per user (or per IP before login), and a much smaller per-IP limit on `POST /auth/login` and `POST /auth/register`. Over it: `429 RATE_LIMITED` with `Retry-After`;
- answers `503 SERVICE_UNAVAILABLE` when the service behind a route doesn't answer;
- passes on `X-Request-ID`, making one if the client didn't send it.

The JWKS (`GET /.well-known/jwks.json` on the user service) is internal: only the gateway reads it.

## Catalog

### GET /events

`200`

```json
{
  "items": [
    { "id": "e1", "name": "Swan Lake", "venue_name": "Saigon Opera House", "starts_at": "2026-12-20T13:00:00Z" }
  ],
  "next_cursor": null
}
```

### GET /events/{id}

`200` Event details: name, status, `starts_at`, `sales_open_at` and the venue.

### GET /events/{id}/seats

The seat layout. It almost never changes, so the CDN can cache it for a long time.

`200`

```json
{ "seats": [ { "id": "s1", "row_label": "A", "seat_number": "1", "seat_type": "VIP" } ] }
```

## Inventory

### GET /events/{id}/availability

Changes every second during a sale, so it is separate from the layout. It is for display only and may be a few seconds old. `POST /holds` makes the real decision.

`200`

```json
{ "currency": "USD", "seats": [ { "seat_id": "s1", "price_cents": 5000, "available": true } ] }
```

HELD and BOOKED seats both show as `"available": false`. An unknown event returns `404 EVENT_NOT_FOUND`. In Phase 6 this becomes a Redis bitmap, because JSON for 50k seats is too large.

### POST /holds

Holds all the requested seats, or none of them. Maximum 6 seats.

```json
{ "event_id": "e1", "seat_ids": ["s1", "s2"] }
```

`201`

```json
{
  "hold_id": "h1",
  "seat_ids": ["s1", "s2"],
  "total_cents": 10000,
  "currency": "USD",
  "expires_at": "2026-12-20T13:10:00Z"
}
```

| Error | When |
|---|---|
| `400 INVALID_SEATS` | No seats, more than 6, or seats not in this event |
| `409 SEAT_TAKEN` | At least one seat is taken. `details.seat_ids` lists them |
| `409 ACTIVE_HOLD_EXISTS` | The user already has an active hold for this event |
| `409 SALES_NOT_OPEN` | Sales haven't started |

**Grace period (internal):** `expires_at` is 10 minutes, but the seats are kept for 12 (`Ticket.held_until`). This leaves time for a payment made at the last second. See [Late payments](#late-payments).

### DELETE /holds/{id}

`204` Seats are available again. Calling it twice also returns 204, and so does an expired hold.

Errors: `404 HOLD_NOT_FOUND` (no such hold, or another user's), `409 HOLD_ALREADY_USED` if a booking exists for it. Cancel the booking instead.

## Booking

### POST /bookings

Creates the order and starts the payment. It does not wait for the payment to finish.

```json
{ "hold_id": "h1" }
```

`201`

```json
{
  "booking_id": "b1",
  "status": "PENDING_PAYMENT",
  "total_cents": 10000,
  "currency": "USD",
  "expires_at": "2026-12-20T13:10:00Z",
  "client_secret": "..."
}
```

The frontend then:

1. Uses `client_secret` to show Stripe's payment form. Card details go straight to Stripe, never through our servers.
2. Calls `GET /bookings/{id}` every 2 seconds until the status is no longer `PENDING_PAYMENT`.

| Error | When |
|---|---|
| `404 HOLD_NOT_FOUND` | No such hold, or it belongs to another user |
| `409 HOLD_EXPIRED` | More than 10 minutes have passed |
| `409 HOLD_ALREADY_USED` | A booking already exists for this hold |

### GET /bookings/{id}

`200`

```json
{
  "booking_id": "b1",
  "event_id": "e1",
  "status": "CONFIRMED",
  "items": [ { "seat_id": "s1", "price_cents": 5000 }, { "seat_id": "s2", "price_cents": 5000 } ],
  "total_cents": 10000,
  "currency": "USD"
}
```

| Status | Meaning |
|---|---|
| `PENDING_PAYMENT` | Waiting for Stripe |
| `CONFIRMED` | Paid, and the seats are booked |
| `CANCELLED` | Cancelled by the user or by us. A refund follows if it was paid |
| `EXPIRED` | Not paid in time |
| `REFUNDED` | The money has been returned |

### GET /bookings

`200` The user's bookings, newest first. Optional filter: `?event_id=`.

### POST /bookings/{id}/cancel

`202` `{ "booking_id": "b1", "status": "CANCELLED" }`

- **Not paid yet:** cancel the payment and release the seats.
- **Paid:** release the seats and start a refund. The status becomes `REFUNDED` when Stripe confirms it.

Cancelling twice returns the same response.

Errors: `409 EVENT_STARTED`, `409 NOT_CANCELLABLE` (the booking has expired)

## Payment

### POST /webhooks/stripe

Stripe calls this; no client does. Full path: `POST /api/v1/webhooks/stripe` on the payment service. Locally `stripe listen` (the `stripe-cli` compose service) forwards test-mode events to it.

1. Check the `Stripe-Signature` header against our webhook secret. If it doesn't match, return `400`. Without this check, anyone could send a fake "paid" message.
2. In one transaction: save the Stripe event ID in `processed_messages`, update the payment (or refund), and write the event to `outbox`.
3. Return `200`.

If the event ID is already saved, return `200` and do nothing. Any other error returns `500`, and Stripe sends the event again later (it retries for days), which is safe for the same reason.

| Stripe event | Payment does | Event on `payment.events` |
|---|---|---|
| `payment_intent.succeeded` | Payment `SUCCEEDED` (once) | `PaymentSucceeded` |
| `payment_intent.payment_failed` | Payment `FAILED` (once) | `PaymentFailed` |
| `payment_intent.canceled` | Payment `CANCELLED` | none (booking cancelled it itself) |
| `refund.created`, `refund.updated` (`charge.refund.updated` in older API versions) | When the refund has succeeded: refund and payment `REFUNDED` (once) | `PaymentRefunded` |
| `refund.failed` | Refund marked failed, for a person to look at | none |
| anything else | Nothing | none |

`PaymentSucceeded` can also come from `CancelPayment`: if Stripe says the intent was already paid, the payment is marked `SUCCEEDED` there and the event is written once, whichever path sees it first.

## Internal calls (gRPC)

| Caller → service | Call | Result |
|---|---|---|
| booking → inventory | `GetHold(hold_id)` | Owner, event, seats, prices, expiry |
| booking → inventory | `ConfirmHold(hold_id, booking_id)` | `CONFIRMED` or `SEATS_LOST` |
| booking → payment | `CreatePayment(booking_id, amount, currency)` | `client_secret` |
| booking → payment | `CancelPayment(booking_id)` | `CANCELLED` or `ALREADY_PAID` |
| booking → payment | `RefundPayment(booking_id)` | Refund started |
| notification → user | `GetUser(user_id)` | Username and email, or `NOT_FOUND` |

All of these have a timeout and are safe to retry.

## Events (Kafka)

Every service writes its events to its own `outbox` table, in the transaction that made the change. A relay sends them to the service's topic; see [ADR: Kafka](adr/kafka.md). Locally the broker is Redpanda (`redpanda:9092` inside compose, `localhost:19092` from your machine), and Redpanda Console on http://localhost:8090 shows topics, messages and consumer groups.

| Topic | Key | Events | Read by |
|---|---|---|---|
| `inventory.events` | hold ID | `SeatsHeld`, `SeatsBooked`, `HoldExpired`, `HoldReleased` | booking (`HoldExpired`, `HoldReleased`); catalog later |
| `payment.events` | payment ID (one per booking) | `PaymentSucceeded`, `PaymentFailed`, `PaymentRefunded` | booking |
| `booking.events` | booking ID | `BookingConfirmed`, `BookingCancelled`, `BookingExpired`, `BookingRefunded` | inventory (frees the seats of a paid `BookingCancelled`), notification (emails) |

Each topic has a dead-letter topic `<topic>.dlq` (3 partitions each locally).

**Envelope.** The message value is the same JSON in every service:

```json
{
  "event_id": "9b1f...",
  "event_type": "BookingConfirmed",
  "aggregate_id": "b1",
  "occurred_at": "2026-12-20T13:04:00Z",
  "payload": { }
}
```

**Delivery.** At least once: the same `event_id` can arrive twice. Consumers save `event_id` in `processed_messages` in the same transaction as their change, and skip one they have seen. Order holds per key only (all events of one hold, payment or booking). A message that still fails after 5 tries goes to `<topic>.dlq`. Unknown event types are skipped, so a producer can add events without breaking anyone.

### inventory.events

| Event | When | Payload |
|---|---|---|
| `SeatsHeld` | `POST /holds` | `hold_id`, `user_id`, `event_id`, `seat_ids`, `expires_at` |
| `SeatsBooked` | `ConfirmHold` booked the seats | `hold_id`, `booking_id`, `user_id`, `event_id`, `seat_ids` |
| `HoldExpired` | The sweeper (or the user's next `POST /holds`) expired the hold | `hold_id`, `user_id`, `event_id`, `seat_ids` |
| `HoldReleased` | `DELETE /holds/{id}` or `ReleaseHold` | `hold_id`, `user_id`, `event_id`, `seat_ids` |

### payment.events

Every event has the same payload: `booking_id`, `payment_id`, `amount_cents`, `currency`, `status` (the payment's status after the event: `SUCCEEDED`, `REFUNDED`, ...), and `refund_id` on `PaymentRefunded` only.

| Event | When | Booking does |
|---|---|---|
| `PaymentSucceeded` | Stripe says the intent succeeded | `ConfirmHold`: `CONFIRMED`, or `SEATS_LOST` → `CANCELLED` and refund |
| `PaymentFailed` | A card was declined | Nothing: the user may try another card until the booking expires |
| `PaymentRefunded` | The refund went through | `CANCELLED` → `REFUNDED` |

### booking.events

Every event has the same payload:

| Field | |
|---|---|
| `booking_id`, `user_id`, `event_id`, `hold_id` | IDs |
| `seat_ids` | The booking's seats |
| `total_cents`, `currency` | The price |
| `status` | The booking's status after the event |
| `reason` | `BookingCancelled` only: `USER_CANCELLED`, `SEATS_LOST` or `HOLD_RELEASED` |
| `paid` | `true` if the money was taken (a refund follows a cancel). Inventory frees `BOOKED` seats only for a paid `BookingCancelled`; unpaid seats were already freed by `ReleaseHold` |

| Event | When |
|---|---|
| `BookingConfirmed` | Paid and the seats are booked |
| `BookingCancelled` | User cancel, seats lost after payment, or the hold was released/expired first |
| `BookingExpired` | Not paid in 10 minutes |
| `BookingRefunded` | `PaymentRefunded` arrived for a cancelled booking |

## When payment is unavailable

Booking never waits on Stripe, but it does call the payment service (`CreatePayment`, `CancelPayment`, `RefundPayment`), each with a short timeout. If payment is down or slow:

| Call | What the client sees | What happens after |
|---|---|---|
| `POST /bookings` | `503 SERVICE_UNAVAILABLE` with `Retry-After`. The booking was already saved as `PENDING_PAYMENT`, without a `client_secret` | Retry with the **same** `Idempotency-Key`: it returns the same booking and calls `CreatePayment` again. If the user never retries, the booking expires at 10 minutes |
| `POST /bookings/{id}/cancel` (not paid) | `503`; the booking is unchanged | Retry. Booking must know the payment is stopped before it frees the seats |
| `POST /bookings/{id}/cancel` (paid) | `202 CANCELLED`, the seats are freed | `RefundPayment` failed: the re-driver calls it again every few seconds until payment accepts it (`refund_requested_at` set) |
| 10-minute timer | Nothing; the booking stays `PENDING_PAYMENT` | The re-driver keeps calling `CancelPayment` until payment answers: `CANCELLED` → `EXPIRED`, or `ALREADY_PAID` → confirm |
| `GET /bookings/{id}` | Works: it only reads booking's database | |

So a payment outage never leaves a booking in an unknown state. It stays `PENDING_PAYMENT` (a real state the frontend already shows) and ends once payment is back. Payment results that happened during the outage are in payment's outbox and reach booking through `payment.events` when the relay runs again. `loadtest/chaos/` tests exactly this: it kills payment, booking and inventory during purchases and checks that every booking ends in a final state.

Inventory being down looks the same to the client (`503`, retry with the same key), and the re-driver retries `ReleaseHold` and `ConfirmHold` the same way.

## Late payments

A user can pay at 9:59 while the webhook arrives after the hold has expired.

**At 10 minutes,** booking calls `CancelPayment`:

- `CANCELLED`: the user can no longer pay. The booking becomes `EXPIRED`.
- `ALREADY_PAID`: confirm the booking as normal.

**If the payment result still arrives after 12 minutes** (Stripe or our service was down), booking calls `ConfirmHold`:

| Seats | Result |
|---|---|
| Still held for this user, or free | `CONFIRMED` |
| Any seat taken by someone else | `SEATS_LOST`: refund everything and email the user |
