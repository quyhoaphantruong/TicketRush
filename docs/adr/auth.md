# ADR: Users, tokens and the gateway

## Context

Until Phase 2b every service trusted an `X-User-ID` header. The frontend made one up, and anyone with curl could claim to be anyone. Notification had no real address, so it mailed `<user_id>@example.test`.

Phase 2b adds a **user** service (accounts, passwords, tokens) and a **gateway** (one public entry point). This ADR records how they split the work.

## Decision

**Trust boundary.** Only the gateway checks tokens. It verifies the JWT, deletes any `X-User-ID` the client sent, and sets `X-User-ID` from the token's `sub`. Services behind it keep reading `X-User-ID` and never see a token.

This is only safe if clients can't reach the services directly:
- **Locally**, the services still publish their ports for curl and the practice exercises, so the gap is still open there, on purpose.
- **From Phase 3**, only the gateway gets an Ingress, and a NetworkPolicy lets only the gateway reach the services' public ports.

**Signing: Ed25519 with JWKS.**
- The user service holds the private key and signs tokens (`alg: EdDSA`, header `kid`).
- It publishes the public key at `GET /.well-known/jwks.json`.
- The gateway fetches the JWKS at startup. When a token's `kid` is unknown, it fetches again, at most once every 30 seconds.

| Option | For | Against |
|---|---|---|
| HS256, one shared secret | Simplest; one env var | Every verifier can also forge tokens; rotating means changing every service at once |
| RS256 | Very common | Big keys and slow signing |
| **Ed25519 + JWKS (chosen)** | The gateway can verify but never mint; small fast keys; rotate by adding a new `kid` | One more endpoint, and the gateway must cache keys |

The key is a PKCS#8 PEM file (`JWT_PRIVATE_KEY_FILE`). Locally a one-shot compose job (`user keygen -if-missing`) writes it into a named volume. It is never committed. In AWS it would come from Secrets Manager.

**Tokens.**
- Claims: `sub` (user ID), `iss` = `ticketrush-user`, `aud` = `ticketrush`, `iat`, `exp`.
- There is only an access token, valid for 1 hour, with no refresh token.
- The frontend keeps it in `localStorage` and sends `Authorization: Bearer`. When it gets a 401, it sends the user to log in again.
- Given up:
  - **No revocation.** Logging out deletes the token in the browser, but a stolen token works until it expires. A short lifetime limits the damage. A deny-list in Redis, or refresh tokens with a 5-minute access token, would fix it later.
  - **`localStorage` is readable by any script on the page.** An XSS bug could steal the token. An httpOnly cookie avoids that, but then needs CSRF protection. Accepted for a demo with no third-party scripts.

**Passwords.**
- Stored as bcrypt hashes, cost 12.
- Login gives the same 401 `INVALID_CREDENTIALS` for an unknown email and a wrong password.
- For an unknown email it still checks the password against a dummy hash, so the response time doesn't reveal which emails exist.

**Email for notification.** Notification calls `user.v1.UserService/GetUser` on the user service's internal port (9094) when it sends an email.
- We considered copying the email into booking's events instead: no extra call, but addresses would then sit in Kafka topics and DLQs, and an email change would never reach events already sent.
- If the user service is down, the consumer retries, and the message goes to the DLQ like any other failure. Nobody is waiting for the email, so a delay is fine.

**Rate limiting (gateway, Redis).**
- A fixed one-minute window: `INCR` and `EXPIRE` on `rl:<bucket>:<who>:<minute>` in one pipeline.
- `<who>` is the user ID after login, otherwise the client IP.
- `POST /auth/login` and `POST /auth/register` share a much smaller per-IP bucket, to slow down password guessing.
- Over the limit, the gateway answers `429` with `Retry-After` set to the seconds left in the window.
- The counters live in Redis, so the limit holds across several gateway pods (Phase 3).
- If Redis is down, the gateway lets requests through and logs a warning. An outage of the limiter shouldn't take the whole site down.
- A fixed window can allow up to twice the limit around a minute boundary; that is fine here.

## Consequences

- Services stay simple: no JWT code outside the user service and the gateway.
- Adding a service means adding a route in the gateway.
- The gateway is on every request's path, so it must be stateless and run several pods (Phase 3).
- Tokens can't be revoked before they expire (see above).
