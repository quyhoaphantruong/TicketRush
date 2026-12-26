# ADR: Kubernetes, locally

## Context

Phase 3 moves the system from docker compose to Kubernetes, on one machine first. AWS (Phase 5) should reuse the same manifests.

## Decisions

**k3d for the cluster.** It runs k3s inside Docker, with Traefik, metrics-server and working NetworkPolicy included. kind is closer to plain Kubernetes, but we would install those ourselves.

**Kustomize for our manifests.** They stay plain YAML: a shared `base`, plus an overlay per environment. Helm's templates pay off when many people install the same app with different settings, which isn't our case.

**CloudNativePG for Postgres.** One primary and two replicas. When the primary dies the operator promotes a replica. A plain StatefulSet only restarts the pod: scaled to 3, it would be three unrelated databases. On AWS this is replaced by RDS.

**Migrations are Jobs**, run before the apps. Running them at app startup would make every pod race to change the schema.

**Two probes.**

| Probe | Checks | When it fails |
|---|---|---|
| `/healthz` (liveness) | The process answers | The container is restarted |
| `/readyz` (readiness) | The database is reachable | The pod gets no traffic |

Liveness ignores the database on purpose. Otherwise a database outage would restart every pod, which fixes nothing.

**NetworkPolicy closes the `X-User-ID` gap** described in [auth.md](auth.md): only the gateway can reach the services' public ports. Only incoming traffic is restricted.

## What testing showed (2026-12-27)

| Test | Result |
|---|---|
| Restart catalog, gateway and web under load | 8,570 requests, none failed |
| Load on catalog | Scaled from 2 to 6 pods |
| Delete every app pod | All ready again after 14 seconds |
| Kill the Postgres primary | New primary after 2 seconds; a purchase and its email completed within 4 to 6 seconds |

Two problems found on the way:

- **Emails stalled after a failover.** Booking's outbox relay was still connecting to the dead primary. Linux retries that for about 2 minutes, and we had set no limit. Nothing was lost, only late. Fixed with `connect_timeout=3` in the database URLs.
- **Migrations failed on the second `up.sh`.** A new pod's network access arrives a moment after the pod, and with `restartPolicy: Never` every retry was a new pod. Fixed with `OnFailure`, which retries in the same pod.

## Known limits

- A connection that is already open when the primary's machine vanishes has no time limit, so a query on it could still hang for minutes. The failover tests did not hit this.
- Redpanda and Redis run as one pod each. Redis may lose its data; while Redpanda is down, events wait in the outbox.
- booking can't run 2 pods until real payments replace the fake ones.
