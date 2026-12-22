# web: the TicketRush frontend

A small React + Vite + TypeScript app that drives the whole purchase in a browser:

**event list → event page with seat map → hold → booking → checkout (Stripe Elements) → booking status → my bookings**

| Page | URL | Calls |
|---|---|---|
| Event list | `/` | catalog `GET /api/v1/events` (with `next_cursor` paging) |
| Event + seat map | `/events/:id` | catalog `GET /api/v1/events/{id}` and `/seats` (layout), inventory `GET /api/v1/events/{id}/availability` (refreshed every 5 s) |
| Hold | same page | inventory `POST /api/v1/holds` (`Idempotency-Key`), `DELETE /api/v1/holds/{id}`; shows a countdown to `expires_at` |
| Create booking | same page | booking `POST /api/v1/bookings` (`Idempotency-Key`), returns `client_secret` |
| Checkout | `/bookings/:id/checkout` | Stripe Elements with `client_secret`, or the dev `POST /dev/bookings/{id}/pay` button |
| Booking status | `/bookings/:id` | booking `GET /api/v1/bookings/{id}` every 2 s until `CONFIRMED`, `CANCELLED`, `EXPIRED` or `REFUNDED` |
| My bookings | `/bookings` | booking `GET /api/v1/bookings`, `POST /api/v1/bookings/{id}/cancel` |

## Run it

You need Node 22 and the services running (see the root README):

```sh
docker compose --profile app up -d --build   # postgres, redpanda, the services, the gateway, ...
cd web
npm install
cp .env.example .env.local                   # optional: Stripe key, proxy targets
npm run dev                                  # http://localhost:5173
```

Or run the frontend in compose too: the `web` service (profile `app`) is the same dev
server on port 5173, proxying to the services by their compose names.

Other scripts: `npm test` (Vitest), `npm run lint` (oxlint), `npm run build` (type check + production build into `dist/`).

## How it reaches the services

Every call goes to the **gateway** (`services/gateway`), which checks the login token and
routes the call to catalog, inventory, booking or user. The Vite dev server proxies two
prefixes to it, path unchanged (`vite.config.ts`):

| Browser path | Goes to | Default target |
|---|---|---|
| `/api/*` | gateway | `http://localhost:8000` (`GATEWAY_URL`) |
| `/dev/*` | gateway → booking (only with `DEV_FAKE_PAYMENTS=true`) | same |

Because the browser only talks to the dev server, the services need no CORS headers.

## Accounts

**Sign up** (`POST /api/v1/auth/register`) creates an account and logs you in.
**Log in** (`POST /api/v1/auth/login`) returns a JWT, valid for 1 hour.

- **Where the token lives:** in `localStorage`. The app sends it as `Authorization: Bearer` on calls that need a user. It never sends `X-User-ID`: the gateway sets that from the token. See [docs/adr/auth.md](../docs/adr/auth.md).
- **When the token expires:** the gateway answers 401, or the token's `exp` passes. The app then signs you out, and protected pages send you to `/login?next=…`, which brings you back after you log in.
- **What needs an account:**
  - browsing events and seat maps is public;
  - holding seats, checkout and *My bookings* need an account;
  - *Hold* asks you to log in first.
- **The header** shows your username (from `GET /api/v1/me`) and a **Log out** button.
- **Trying two buyers on the same seat:** use two browsers, or a private window, with two accounts.
- **Confirmation emails** go to the address you signed up with. Locally they land in Mailpit at http://localhost:8025.

## Payments

The checkout page picks how to pay from the booking's `client_secret`:

- **Fake payments (default in compose).** booking runs with `DEV_FAKE_PAYMENTS=true` and
  hands out secrets starting with `fake_`. The page then shows a dev-only
  **Simulate successful payment** button that calls `POST /dev/bookings/{id}/pay`.
  `VITE_DEV_FAKE_PAYMENTS=true` forces the button on.
- **Stripe test mode.** With a real Stripe client secret and
  `VITE_STRIPE_PUBLISHABLE_KEY=pk_test_...` set, the page shows Stripe's Payment Element.
  Card details go straight to Stripe, never through our services. Test cards:

  | Card | Result |
  |---|---|
  | `4242 4242 4242 4242` | succeeds |
  | `4000 0025 0000 3155` | asks for 3-D Secure |
  | `4000 0000 0000 9995` | declined (insufficient funds) |

  Use any future expiry date, any CVC and any postcode. After Stripe accepts the payment
  the status page waits for the webhook to turn the booking `CONFIRMED`.
- If the secret is real but no publishable key is set, the page says **Stripe is not configured**.

Only ever use a **test** publishable key. Never put a secret key (`sk_...`) in any
`VITE_` variable: those end up in the JavaScript sent to the browser.

## Environment variables

| Variable | Used by | Default |
|---|---|---|
| `VITE_STRIPE_PUBLISHABLE_KEY` | browser | empty (Stripe not configured) |
| `VITE_DEV_FAKE_PAYMENTS` | browser | `false` |
| `GATEWAY_URL` | dev-server proxy | `http://localhost:8000` |
| `VITE_API_BASE` | browser | empty: same origin, through the proxy |

Put them in `web/.env.local` (git-ignored) or the shell environment.

## What the browser remembers

The APIs don't let the client read back two things, so the tab keeps them in `sessionStorage`:

- **The current hold** (there is no `GET /holds`), so a reload keeps the countdown and the
  *Release seats* button. If the hold is lost (another tab, a cleared session),
  `POST /holds` answers `ACTIVE_HOLD_EXISTS` until the hold expires after 10 minutes.
- **The booking's `client_secret`** (`GET /bookings/{id}` doesn't return it). Checkout
  works in the tab that created the booking.

Retries reuse their `Idempotency-Key`, so pressing a button twice or retrying after a
timeout never makes a second hold or booking.

## Layout

```
src/
  lib/api.ts         typed API client (fetch, errors, headers) + tests
  lib/types.ts       JSON shapes from docs/03-api-design.md
  lib/logic.ts       pure helpers: seat map, countdown, money, statuses, payment mode + tests
  lib/session.ts     sessionStorage for the hold and the client secret
  lib/auth.ts        the login token: save, read, expiry, safe ?next= + tests
  auth-context.ts    useAuth() / useSession()
  pages/             one component per page
  components/        seat map, countdown, Stripe form, ...
```
