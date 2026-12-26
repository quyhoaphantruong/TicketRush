# TicketRush: Ticket Booking Microservices (Learning Plan)

Goals: practice **AWS**, learn **Kubernetes**, write it in **Go**, and practice **system design** (microservices, scaling, consistency).

> Rule zero: push to GitHub on day one. Keep design docs, ADRs and Terraform state (in S3) outside your local machine.

Ticket booking is good practice because the hard problems are real ones. Thousands of people want the same few seats at the same moment. You must never sell a seat twice. And payment happens in a separate system, which can fail partway through.

---

## 1. Services (all in Go)

| Service | What it does | What it teaches |
|---|---|---|
| **gateway** | Checks login tokens (JWT), rate limiting, routing | Edge concerns, token-bucket rate limiting |
| **user** | Sign-up, login, profile | Basic CRUD service |
| **catalog** | Events, venues, seat maps (mostly reads) | Caching with Redis, CDN, keeping reads separate from writes (CQRS) |
| **inventory** | Holding seats for a few minutes, releasing them, confirming them | **Strong consistency** and concurrency control. This is the most important service |
| **booking** | Order lifecycle; coordinates the steps of a purchase (a "saga") | Distributed transactions, undoing steps when one fails |
| **payment** | Fake payment provider, or Stripe test mode | Idempotency keys, webhooks, retries |
| **notification** | Email (AWS SES) after a booking | Async consumers, dead-letter queue (DLQ), at-least-once delivery |
| **waiting-room** | Virtual queue for flash sales | Protecting the system under load, admission tokens |

**Stack:** Go (`chi` or `connect-go`/gRPC, `pgx` + `sqlc`, `slog`), PostgreSQL, Redis, Kafka (Redpanda locally), OpenTelemetry.

---

## 2. System design problems to solve (and write down)

- **No double booking.** Compare three approaches:
  - Postgres `SELECT … FOR UPDATE`
  - optimistic locking with a version column
  - a Redis `SET NX PX` hold plus a unique `(event_id, seat_id)` constraint in the database as the final safety net

  Write an ADR on which you chose and why.
- **Seat hold expiry.** Hold a seat for 10 minutes. Decide how it is released: a TTL, a sweeper job, or delayed messages.
- **Saga.** The steps are reserve → pay → confirm. If payment fails, release the seat. Decide between orchestration (one service directs the steps) and choreography (services react to each other's events).
- **Transactional outbox.** Write the database row and the outgoing event in one transaction, so you never update the database and then lose the event. A relay publishes the event to Kafka afterwards.
- **Idempotency.** Payment retries must not charge twice. Kafka consumers must cope with receiving the same message more than once.
- **Where eventual consistency is OK:** notifications, search, analytics. Where strong consistency is required: inventory.
- **Flash sale.** Example: 50k seats and 500k users in the first minute.
  - Do the capacity estimate (requests per second, storage, bandwidth).
  - Design the waiting room.
  - Deal with hot partitions: one popular event gets all the traffic.
- **Resilience:** timeouts, retries with backoff, circuit breakers, bulkheads, graceful shutdown.

---

## 3. Phases

### Phase 0: Design on paper (about 1 week)
- [x] Functional and non-functional requirements
- [x] Capacity estimation
- [x] API contracts
- [x] Data model
- [x] High-level diagram
- [ ] First ADRs: database choice, sync vs async calls between services, monorepo layout (written so far: hold sweeper, saga)

Do this the way you would in a system design interview. It is the practice.

### Phase 1: Core booking, running locally
- [x] Build catalog, inventory and booking with `docker compose`, Postgres and Redis (the services run together against the compose Postgres; their Docker images are not built yet)
- ✅ Exit test: 1,000 goroutines try to grab the same seat, and exactly one wins

### Phase 2: Async flows and the saga
- [x] Add Kafka (Redpanda locally, with Redpanda Console on :8090) and a topic per service with a `.dlq` topic each (`docs/adr/kafka.md`)
- [x] Outbox relay: each service sends its `outbox` table to Kafka (`pkg/outbox`)
- [x] Consumers that commit after the handler, dedupe on `event_id` and send poison messages to the DLQ (`pkg/consume`)
- [x] Wire inventory (publishes hold events, frees the seats of cancelled paid bookings) and booking (publishes booking events, feeds payment and inventory events into the saga)
- [x] Payment service: Stripe test mode, `CreatePayment` / `CancelPayment` / `RefundPayment`, webhook → `payment.events`
- [x] Notification service: reads `booking.events`, sends email (Mailpit locally)
- [x] Handle hold expiry and compensation (undoing earlier steps): sweeper, saga compensation, refunds, freeing seats of cancelled paid bookings
- [x] Build a small web frontend (`web/`). It needs only a few pages: event list → seat map (catalog layout + inventory availability) → hold → pay with Stripe Elements using `client_secret` → booking status page that checks `GET /bookings/{id}` every 2 seconds. The card form must run in a browser, so this is the first phase that needs a UI. Before this, curl is enough
- ✅ Exit test: kill payment partway through a purchase. The system recovers and the seat is released or confirmed. It never stays in limbo.
- Exit test script: `loadtest/chaos/` (kills payment, booking and inventory during purchases, then checks the invariants in Postgres). Not yet run against the live stack. **Parked on 2026-12-25** together with the real Stripe path, to work on Phase 3 first. To test killing payment, the script first needs a way to pay without the `/dev` route (for example a small fake Stripe server): fake payments bypass the payment service

### Phase 2b: Real users (user service and gateway)
- [x] **user** service: sign-up, login, profile with email; issues Ed25519-signed JWTs and publishes the JWKS (`docs/adr/auth.md`)
- [x] **gateway**: checks the JWT, sets `X-User-ID`, routes `/api/v1/*`, rate limiting in Redis
- [x] Frontend: log in instead of a made-up user ID
- [x] Notification looks up the user's email over gRPC (`user.v1.UserService/GetUser`) instead of a placeholder address
- ✅ Exit test: a user signs up, logs in, buys a ticket in the browser, and gets the confirmation email in Mailpit
- [x] Exit test passed on 2026-12-25 in the browser, on the full compose stack with fake payments (`DEV_FAKE_PAYMENTS=true`). The real Stripe path is still to be tried end to end

Why here: until now every service trusts an `X-User-ID` header that curl or the frontend makes up, and notification has no real address to send to. Both are fine for testing the saga, but not for a demo. Doing it before Phase 3 means Kubernetes gets the final set of services and one Ingress in front of the gateway, instead of re-plumbing routes later. It is small (basic CRUD, a JWT middleware), so it doesn't hold up the harder phases.

### Phase 3: Kubernetes, locally
- [x] Use `k3d` with Kustomize (`deploy/k8s`, `docs/adr/kubernetes.md`)
- [x] Learn Deployments, Services, Ingress, ConfigMaps and Secrets
- [x] Learn liveness/readiness probes, resource requests, the Horizontal Pod Autoscaler (HPA) and PodDisruptionBudgets
- [x] Run Postgres with the CloudNativePG operator
- ✅ Exit test: the whole system runs with one command, and pods heal themselves when you delete them
- [x] Exit test passed on 2026-12-27: `deploy/k8s/up.sh` starts everything; after deleting every app pod, then the Postgres primary, purchases still worked. Fake payments; the payment service is not deployed (it needs Stripe keys)

### Phase 4: Observability and resilience
- [ ] Tracing: OpenTelemetry → Tempo or Jaeger
- [ ] Metrics: Prometheus + Grafana. Logs: Loki
- [ ] Define the four golden signals (latency, traffic, errors, saturation) and SLOs (service level objectives)
- [ ] Chaos testing: kill pods, add network latency
- ✅ Exit test: you can follow one booking across every service in a single trace

### Phase 5: AWS
- [ ] Infrastructure with Terraform
- [ ] Platform: EKS (managed Kubernetes), ECR (container images), AWS Load Balancer Controller
- [ ] Data stores: RDS Postgres and ElastiCache Redis
- [ ] Messaging and email: SQS/SNS or self-hosted Kafka, plus SES
- [ ] Secrets and access: Secrets Manager with External Secrets, and Pod Identity for AWS permissions
- [ ] Delivery: S3 and CloudFront for the frontend built in Phase 2
- [ ] CI/CD: GitHub Actions (signing in to AWS with OIDC instead of stored keys) and ArgoCD for GitOps
- ✅ Exit test: `git push` deploys automatically

### Phase 6: Scale it
- [ ] Add the waiting-room page to the frontend: users wait there until they get an admission token
- [ ] Simulate a flash sale with a k6 load test
- [ ] Add scaling: KEDA (scales on Kafka backlog), Karpenter (adds nodes), read replicas, cache tuning
- [ ] Find the bottleneck, fix it, and measure again
- [ ] Write it up like a production postmortem

### Stretch goals
- Full-text search with OpenSearch fed by Debezium (CDC, change data capture)
- Multi-AZ failover drill
- mTLS with Linkerd
- Multi-region read paths

---

## 4. AWS cost (important)

The EKS control plane costs about $73 a month and a NAT gateway about $32 a month, even when idle. So:
- Do phases 0–4 **entirely locally**, which costs nothing.
- On AWS, run `terraform apply` when you start a session and `terraform destroy` when you finish.
- Set an **AWS Budget alarm** (for example $20) before you create anything.
- Use spot instances for nodes, and avoid MSK (managed Kafka). Run Kafka in the cluster with Strimzi or use SQS instead.

---

## 5. Repo layout (monorepo)

```
ticketrush/
  docs/        design.md, adr/, diagrams/
  services/    gateway/ user/ catalog/ inventory/ booking/ payment/ notification/ waitingroom/
  web/         frontend (Phase 2): event list, seat map, checkout, booking status
  pkg/         shared: outbox, otel, config, errors
  api/         proto / openapi
  deploy/      helm/ or kustomize/, argocd/
  infra/       terraform/
  loadtest/    k6 scripts
```
