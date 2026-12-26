# Gateway

The one public entry point. It routes `/api/v1/*` to the service that owns the route, checks access tokens, sets `X-User-ID`, and rate limits. It has no database. See [docs/adr/auth.md](../../docs/adr/auth.md).

## Routes

| Route | Service | Token |
|---|---|---|
| `POST /api/v1/auth/login`, `POST /api/v1/auth/register` | user | no (strict per-IP limit) |
| `GET /api/v1/me` | user | yes |
| `GET /api/v1/events/{id}/availability` | inventory | no |
| `GET /api/v1/events`, `GET /api/v1/events/*` | catalog | no |
| `/api/v1/holds`, `/api/v1/holds/*` | inventory | yes |
| `/api/v1/bookings`, `/api/v1/bookings/*` | booking | yes |
| `POST /api/v1/webhooks/stripe` | payment | no (Stripe signs it); never rate limited |
| `/dev/*` | booking | yes; only with `DEV_ROUTES=true` |
| anything else | — | `404 NOT_FOUND` |

The path goes to the service unchanged. The JWKS and the services' internal ports are never routed.

## What happens to each request

1. **`X-Request-ID`**: kept if the client sent a sane one, otherwise a new UUID. Sent on to the service and back to the client.
2. **Body cap**: over 1 MiB gets `413 BODY_TOO_LARGE`, whether or not the client declared the size.
3. **Identity**:
   - the client's `X-User-ID` is always deleted;
   - a valid `Authorization: Bearer` token (EdDSA, `iss`, `aud`, `exp`; see `internal/auth`) sets `X-User-ID` = the token's `sub`;
   - the `Authorization` header itself is not passed on;
   - a bad token on a public route is ignored, so an old token in the browser doesn't break browsing;
   - on a protected route it gets `401 UNAUTHORIZED`;
   - if the signing keys can't be fetched, the answer is `503`.
4. **Rate limit** (Redis; `internal/ratelimit`):
   - a fixed one-minute window, counted per user when signed in, otherwise per client IP;
   - the answer carries `X-RateLimit-Limit` / `X-RateLimit-Remaining`;
   - over the limit: `429 RATE_LIMITED` with `Retry-After`;
   - Redis down: requests pass, and one warning is logged per 5 seconds.
5. **Proxy**: `httputil.ReverseProxy` adds `X-Forwarded-For`. A service that can't be reached gets `503 SERVICE_UNAVAILABLE` with `Retry-After`. It waits up to 30s for the answer to start.
6. **Access log**: one JSON line with `method`, `path`, `route` (the pattern, e.g. `/api/v1/bookings/*`), `status`, `duration_ms`, `user_id`, `request_id`, `client_ip`.

**Client IP** is the TCP peer. `X-Forwarded-For` from clients is not trusted, because anyone can write it. Locally, everyone using the Vite dev server shares its IP, which is fine for one developer. Behind an Ingress, set `TRUSTED_PROXIES` to the Ingress's address range: then the header is read, from the right, but only on requests that come from there.

## Signing keys

At startup the gateway fetches `JWKS_URL` (default `USER_URL/.well-known/jwks.json`), retrying 5 times. If that fails it still starts: public routes don't need keys. A token whose `kid` isn't cached triggers one more fetch, at most every 30s, so made-up `kid`s can't flood the user service. That fetch is also how a rotated key is picked up.

## Configuration

| Env | Default | |
|---|---|---|
| `USER_URL`, `CATALOG_URL`, `INVENTORY_URL`, `BOOKING_URL`, `PAYMENT_URL` | required | e.g. `http://booking:8080` |
| `JWKS_URL` | `USER_URL` + `/.well-known/jwks.json` | |
| `REDIS_URL` | empty: no rate limiting | |
| `RATE_LIMIT_PER_MINUTE` | `300` | `0` turns it off |
| `AUTH_RATE_LIMIT_PER_MINUTE` | `10` | `0` turns it off |
| `TRUSTED_PROXIES` | empty | Comma-separated CIDRs that may set `X-Forwarded-For`, e.g. `10.42.0.0/16`. Empty: the header is ignored |
| `DEV_ROUTES` | `false` | `true` exposes booking's `/dev/*` |
| `PORT` | `8080` | Compose publishes it as `8000` |

## Try it

```
TOKEN=$(curl -s localhost:8000/api/v1/auth/login \
  -d '{"email":"hoa@example.com","password":"correct horse"}' | jq -r .access_token)
curl -s localhost:8000/api/v1/me -H "Authorization: Bearer $TOKEN"
curl -si localhost:8000/api/v1/bookings -H "X-User-ID: $(uuidgen)"   # 401: spoofing doesn't work
```

## Tests

```
go test ./...
```

No Docker needed: services are `httptest` servers and Redis is `miniredis`.
