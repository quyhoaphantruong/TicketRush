# Kubernetes practice: TicketRush

Hands-on exercises for running TicketRush on a local cluster (kind or k3d), ahead of Phase 3 in `plan.md`. Each one has three parts:

- **Do**: the commands to run (and, where needed, a manifest to write).
- **Predict**: write your answer down *before* you run anything.
- **Check**: how to see what really happened. The expected answer is folded under "Answer".

The manifests here are deliberately small and hand-written. Phase 3 turns them into Helm or Kustomize. Keep your copies in a scratch folder, for example `~/tr-k8s/`, not in the repo.

## Facts about our services that the exercises depend on

| Service | Ports | Needs (env) | Health | On SIGTERM |
|---|---|---|---|---|
| inventory | 8080 public REST, 9090 internal connect/gRPC (h2c + HTTP/1.1) | `DATABASE_URL`, `PORT`, `INTERNAL_PORT`, optional `KAFKA_BROKERS` | `GET /healthz` on 8080 | stops workers (sweeper, relay, consumer), then `Shutdown` with 15 s for in-flight requests |
| catalog | 8080 | `DATABASE_URL`, `PORT`, optional `REDIS_URL` | `GET /healthz` | `Shutdown`, 15 s |
| booking | 8080 | `DATABASE_URL`, `PORT`, `INVENTORY_URL` (the 9090 address), optional `KAFKA_BROKERS`, `DEV_FAKE_PAYMENTS` | `GET /healthz` | stops re-driver, relay, consumer; `Shutdown`, 15 s |
| payment | 8080 Stripe webhook, 9090 internal connect/gRPC | `DATABASE_URL`, `STRIPE_SECRET_KEY` (`sk_test_…`), `STRIPE_WEBHOOK_SECRET` (`whsec_…`), optional `KAFKA_BROKERS` | `GET /healthz` | refuses to start without test keys; leave it out and use `DEV_FAKE_PAYMENTS` in booking for these exercises |
| notification | 8080 | `DATABASE_URL`, `KAFKA_BROKERS` and `USER_URL` (all **required**), `SMTP_ADDR` | `GET /healthz` | stops the consumer; `Shutdown`, 10 s |
| user | 8080 public REST and JWKS, 9090 internal connect/gRPC | `DATABASE_URL` (the `users` database), `JWT_PRIVATE_KEY_FILE` | `GET /healthz` | `Shutdown`, 15 s |
| gateway | 8080 | `USER_URL`, `CATALOG_URL`, `INVENTORY_URL`, `BOOKING_URL`, `PAYMENT_URL`, optional `REDIS_URL`, `DEV_ROUTES` | `GET /healthz` | `Shutdown`, 15 s. No database |

- Every service **pings Postgres at startup and exits** if it can't reach it.
- Every `/healthz` returns 200 **without** checking the database.
- The images are **distroless, non-root**: there is no shell, `curl` or `sleep` inside.
- The sweeper, the outbox relays and the re-driver all claim rows with `FOR UPDATE SKIP LOCKED`, so several replicas can run them at once.
- Kafka topics have **3 partitions**. Groups: `inventory` reads `booking.events`; `booking` reads `payment.events` + `inventory.events`; `notification` reads `booking.events`.

## 0. Cluster and images

**k3d** (recommended here: k3s enforces NetworkPolicy out of the box):
```bash
k3d cluster create ticketrush --agents 2
```
**or kind** (`ticketrush-kind.yaml` with 1 control-plane and 2 workers):
```bash
kind create cluster --name ticketrush --config ticketrush-kind.yaml
```

Build the images from the repo root (this pulls the Go and distroless base images) and load them into the cluster:
```bash
docker build -t ticketrush/catalog:dev services/catalog    # catalog shares no module, so its folder is the context
for s in inventory booking notification user gateway; do
  docker build -f services/$s/Dockerfile -t ticketrush/$s:dev .
done
for s in catalog inventory booking notification user gateway; do
  k3d image import ticketrush/$s:dev -c ticketrush       # or: kind load docker-image ticketrush/$s:dev --name ticketrush
done
kubectl create namespace ticketrush
kubectl config set-context --current --namespace ticketrush
```

### 0.1 Why `:dev` and not `:latest`?

**Do**: in a Deployment, change the image to `ticketrush/inventory:latest` (tag the image that way first and import it too).

**Predict**: will the pod start?

**Check**: `kubectl get pods`, then `kubectl describe pod <name> | grep -A5 Events`.

<details><summary>Answer</summary>

It won't start. With the tag `:latest`, the default `imagePullPolicy` is `Always`. The kubelet tries to pull `docker.io/ticketrush/inventory:latest`, fails, and the pod sits in `ErrImagePull` / `ImagePullBackOff`, even though the image is on the node.

Any other tag defaults to `IfNotPresent`. You can also set `imagePullPolicy: IfNotPresent` explicitly. In EKS later (Phase 5), tag images with the git SHA, never `latest`.
</details>

---

## 1. Postgres as a StatefulSet

Write this (`postgres.yaml`). It mirrors `docker-compose.yml`: the same image and the same init script, so the `inventory`, `catalog`, `booking`, … databases get created.

```yaml
apiVersion: v1
kind: Secret
metadata: { name: postgres }
stringData: { POSTGRES_USER: ticketrush, POSTGRES_PASSWORD: ticketrush }
---
apiVersion: v1
kind: Service
metadata: { name: postgres }
spec:
  clusterIP: None            # headless: DNS gives the pod IPs, and postgres-0.postgres works
  selector: { app: postgres }
  ports: [{ port: 5432 }]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: { name: postgres }
spec:
  serviceName: postgres
  replicas: 1
  selector: { matchLabels: { app: postgres } }
  template:
    metadata: { labels: { app: postgres } }
    spec:
      containers:
        - name: postgres
          image: postgres:16-alpine
          args: ["-c", "max_connections=200"]
          envFrom: [{ secretRef: { name: postgres } }]
          ports: [{ containerPort: 5432 }]
          readinessProbe:
            exec: { command: ["pg_isready", "-U", "ticketrush"] }
            periodSeconds: 5
          volumeMounts:
            - { name: data, mountPath: /var/lib/postgresql/data }
            - { name: init, mountPath: /docker-entrypoint-initdb.d }
      volumes:
        - name: init
          configMap: { name: postgres-init }
  volumeClaimTemplates:
    - metadata: { name: data }
      spec:
        accessModes: [ReadWriteOnce]
        resources: { requests: { storage: 1Gi } }
```
```bash
kubectl create configmap postgres-init --from-file=deploy/local/postgres-init/
kubectl apply -f postgres.yaml
kubectl get pods,pvc -w
```

### 1.1 Delete the pod

**Do**: create a marker, then delete the pod:
```bash
kubectl exec postgres-0 -- psql -U ticketrush -d booking -c "create table marker(x int); insert into marker values (42)"
kubectl delete pod postgres-0
kubectl get pods -w
```

**Predict**: what name does the new pod get? Is the marker still there? Does the init script run again?

**Check**: `kubectl exec postgres-0 -- psql -U ticketrush -d booking -tAc "select * from marker"`, then `kubectl logs postgres-0 | grep -i init`.

<details><summary>Answer</summary>

The new pod is `postgres-0` again, bound to the same PVC `data-postgres-0`. The marker is still there. The init script does **not** run: the official image runs `/docker-entrypoint-initdb.d` only when the data directory is empty.

That is also why adding a database to `01-create-databases.sql` later does nothing to an existing volume. The READMEs tell you to `CREATE DATABASE` by hand for that reason.
</details>

### 1.2 Scale it to 2

**Do**: `kubectl scale statefulset postgres --replicas 2`, then run the query from 1.1 several times through the Service name:
```bash
for i in 1 2 3 4 5 6; do
  kubectl run psql-$i --rm -i --restart=Never --image=postgres:16-alpine --env PGPASSWORD=ticketrush -- \
    psql -h postgres -U ticketrush -d booking -tAc "select count(*) from marker" 2>&1 | head -1
done
```

**Predict**: is `postgres-1` a replica of `postgres-0`? What do the six queries print?

**Check**: the output, `kubectl get pvc`, and `kubectl exec postgres-1 -- psql -U ticketrush -l`.

<details><summary>Answer</summary>

It is not a replica. `postgres-1` is a second, independent, empty Postgres with its own PVC `data-postgres-1`, initialised by the init script.

The name `postgres` resolves to **both** pod IPs, so some queries print `1` and others fail with `relation "marker" does not exist`. Your services would randomly hit an empty database.

A StatefulSet gives stable names and storage, not replication. Replication is what an operator such as CloudNativePG (Phase 3 in `plan.md`) adds: one primary, streaming replicas, and a `-rw` Service that always points at the primary.

Scale back to 1. Then delete the PVC `data-postgres-1`: scaling down doesn't delete it.
</details>

### 1.3 Delete the StatefulSet

**Do**: `kubectl delete statefulset postgres`, then `kubectl get pvc`, then apply `postgres.yaml` again.

**Predict**: is the data gone?

<details><summary>Answer</summary>

The data is not gone. PVCs created from `volumeClaimTemplates` outlive the StatefulSet, unless you set `persistentVolumeClaimRetentionPolicy`. Re-applying binds `data-postgres-0` again, and the marker is back.

Deleting the **PVC** is what destroys the data, because local-path volumes use the `Delete` reclaim policy.
</details>

---

## 2. Migrations as Jobs

The migrations are plain SQL files in `services/<svc>/db/migrations`. Compose runs them with `migrate/migrate:v4.18.1`; do the same with a Job:

```bash
kubectl create configmap inventory-migrations --from-file=services/inventory/db/migrations/
```
```yaml
apiVersion: batch/v1
kind: Job
metadata: { name: inventory-migrate }
spec:
  backoffLimit: 3
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migrate
          image: migrate/migrate:v4.18.1
          args:
            - -path=/migrations
            - -database=postgres://ticketrush:ticketrush@postgres:5432/inventory?sslmode=disable
            - up
          volumeMounts: [{ name: m, mountPath: /migrations }]
      volumes: [{ name: m, configMap: { name: inventory-migrations } }]
```
Do the same for catalog and booking. Seed inventory with a second Job using `postgres:16-alpine`, `psql -f /seed.sql` and a ConfigMap from `services/inventory/db/seed.sql`, just like the `inventory-seed` service in compose.

### 2.1 Run it twice

**Do**: apply the Job, wait (`kubectl wait --for=condition=complete job/inventory-migrate`), then `kubectl delete job inventory-migrate` and apply it again.

**Predict**: what does the second run log? Does it change the schema?

**Check**: `kubectl logs job/inventory-migrate`, and `select * from schema_migrations` in the inventory DB.

<details><summary>Answer</summary>

It logs `no change`. golang-migrate records the applied version in `schema_migrations` and skips everything up to it. So "migrate up" is safe to run on every deploy, which is the property you need before you automate it.
</details>

### 2.2 Two migrations at once

**Do**: copy the Job to `inventory-migrate-a` and `inventory-migrate-b`. Point both at a **new, empty** database (`create database mig_race`) and apply them together.

**Predict**: do both try to create the tables? Does one fail?

**Check**: both Jobs' logs and their completion status.

<details><summary>Answer</summary>

Both complete. golang-migrate's Postgres driver takes an advisory lock (`pg_advisory_lock`) before migrating, so the second waits, then finds the version already applied.

That's what makes the "migrate in an initContainer" pattern survive `replicas: 3`, where three pods start at once and all try to migrate. It's still a smell: a slow migration blocks every pod's start, and a failing one crash-loops them all. A Job before the rollout (a Helm `pre-upgrade` hook, or an Argo CD sync wave) is the usual answer.
</details>

### 2.3 A broken migration

**Do**: in `mig_race`, add `000002_broken.up.sql` to a copy of the ConfigMap. Make it two statements, where the second fails: `CREATE TABLE ok1(x int); CREATE TABLE tickets(x int);` (`tickets` exists). Run the Job.

**Predict**: what's the Job's status? Is `ok1` created? What does `schema_migrations` say? What does a **re-run** do?

**Check**: the logs, then `select * from schema_migrations` and `\dt ok1`.

<details><summary>Answer</summary>

The Job fails after `backoffLimit` retries.

golang-migrate runs a multi-statement file as one transaction on Postgres, so `ok1` is rolled back. But `schema_migrations` is left at `version 2, dirty = true`. Every re-run then refuses with `Dirty database version 2. Fix and force version.`

To fix it, correct the file, then run the same image with `force 1` and `up` again. Two lessons:
- Write migrations so a failure leaves no half state (here Postgres's transactional DDL did that for you).
- Your deploy pipeline must stop the rollout when the Job fails. It must not start new pods on an old schema.
</details>

### 2.4 App before schema

**Do**: create a fresh database `inventory2` and deploy inventory (section 3) pointing at it, **without** running the Job.

**Predict**: does the pod start? Is it Ready? What does `GET /api/v1/events/<id>/availability` return?

<details><summary>Answer</summary>

It starts and turns Ready: the startup ping works (the database exists), and `/healthz` doesn't look at tables. Then every API call fails with a 500 (`relation "tickets" does not exist`).

A shallow health check can't tell you the app is useless. Order the work: migrations finish, *then* the rollout starts. That ties into exercise 3.3.
</details>

---

## 3. Services and probes on /healthz

A Deployment for inventory (`inventory.yaml`). Copy it for catalog and booking: booking needs `INVENTORY_URL: http://inventory:9090` and `DEV_FAKE_PAYMENTS: "true"`.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata: { name: inventory }
spec:
  replicas: 2
  selector: { matchLabels: { app: inventory } }
  template:
    metadata: { labels: { app: inventory } }
    spec:
      containers:
        - name: inventory
          image: ticketrush/inventory:dev
          env:
            - { name: DATABASE_URL, value: "postgres://ticketrush:ticketrush@postgres:5432/inventory?sslmode=disable" }
            - { name: PORT, value: "8080" }
            - { name: INTERNAL_PORT, value: "9090" }
          ports:
            - { name: http, containerPort: 8080 }
            - { name: internal, containerPort: 9090 }
          readinessProbe:
            httpGet: { path: /healthz, port: http }
            periodSeconds: 5
          livenessProbe:
            httpGet: { path: /healthz, port: http }
            periodSeconds: 10
            failureThreshold: 3
          resources:
            requests: { cpu: 50m, memory: 32Mi }
            limits: { memory: 128Mi }
---
apiVersion: v1
kind: Service
metadata: { name: inventory }
spec:
  selector: { app: inventory }
  ports:
    - { name: http, port: 8080, targetPort: http }
    - { name: internal, port: 9090, targetPort: internal }
```
```bash
kubectl apply -f inventory.yaml && kubectl rollout status deploy/inventory
kubectl port-forward svc/inventory 8080:8080 &
curl -s localhost:8080/api/v1/events/00000000-0000-0000-0000-000000000001/availability | head -c 200
```

### 3.1 A liveness probe on the wrong path

**Do**: change the liveness path to `/health` (no z) and apply.

**Predict**: will the pods turn Ready? How long until the first restart? What does `RESTARTS` look like after 5 minutes?

**Check**: `kubectl get pods -w`, then `kubectl describe pod <pod>` (Events: `Liveness probe failed: HTTP probe failed with statuscode: 404`).

<details><summary>Answer</summary>

They do turn Ready: readiness is still right. Then about every 30 s (`failureThreshold 3 × periodSeconds 10`) the kubelet kills the container, and it restarts with a growing back-off (`CrashLoopBackOff`). After 5 minutes `RESTARTS` is around 5 to 8.

The danger is a liveness probe that is *wrong* or *too strict*: it turns a healthy service into a crash loop. Restore `/healthz`.
</details>

### 3.2 Postgres goes away

**Do**: `kubectl scale statefulset postgres --replicas 0`. Watch `kubectl get pods -w` for a minute and curl the API. Then delete one inventory pod. Then scale Postgres back to 1.

**Predict**
1. While Postgres is gone, do the running inventory pods stay Ready? What does the API return?
2. What happens to the pod you deleted?
3. Once Postgres is back, does everything recover without help?

<details><summary>Answer</summary>

1. They stay Ready and Running, because `/healthz` never touches the database. API calls return 500s.
2. The new pod's startup `Ping` fails, so it exits and goes to `CrashLoopBackOff`.
3. Everything recovers: the old pods' pgx pool reconnects, and the crashing pod starts on its next back-off attempt.

The design question: should readiness check the database? A `/readyz` that pings Postgres takes the pods out of the Service while the database is down, so clients get a fast "no endpoints" error instead of a 500.

But when *all* pods depend on the same database, it takes out all of them at once, so there's nothing to gain in that case. And **liveness must never check a dependency**: if it did, a database outage would restart every pod over and over.

Write down which probes you'd give inventory and why. A common answer is liveness = process alive (our `/healthz`), readiness = can serve, with a short timeout.
</details>

### 3.3 Readiness during a rollout

**Do**: set `replicas: 3` and the strategy `rollingUpdate: { maxUnavailable: 0, maxSurge: 1 }`. Then change an env var and watch `kubectl rollout status` and `kubectl get endpoints inventory -w`.

**Predict**: how many pods are Ready at the lowest point? In what order do pods enter and leave the endpoints?

<details><summary>Answer</summary>

Never fewer than 3 are Ready. A new pod is added, and only once it's Ready (it has joined the endpoints) is an old one terminated, then the next.

Without a readiness probe, "Ready" means only "the process started", and pods would join the endpoints before they listen.
</details>

---

## 4. Graceful shutdown

Run a load loop **inside** the cluster: port-forward sends everything to one pod, so it hides the problem.
```bash
kubectl run load --image=curlimages/curl --restart=Never --command -- sh -c '
  while true; do
    c=$(curl -s -o /dev/null -w "%{http_code}" --max-time 2 http://inventory:8080/api/v1/events/00000000-0000-0000-0000-000000000001/availability)
    [ "$c" = 200 ] || echo "$(date +%T) $c"
    sleep 0.05
  done'
kubectl logs -f load
```

### 4.1 Rolling restart under load

**Do**: `kubectl rollout restart deploy/inventory` (3 replicas, `maxUnavailable: 0`), and watch the `load` logs.

**Predict**: will you see failed requests? If so, which code: `000`, 502 or 500?

**Check**: the `load` logs, plus `kubectl logs <old pod> --previous` or `kubectl logs -f` on a terminating pod, to see the shutdown order.

<details><summary>Answer</summary>

Often a few `000` (connection refused or reset), right as each old pod terminates.

On SIGTERM our code calls `Shutdown` immediately: it stops accepting connections and drains in-flight ones. But removing the pod from the Service endpoints happens *in parallel*, and kube-proxy on each node takes a moment to update. During that gap new connections still go to a pod that no longer listens.

The code's shutdown is correct; it's the timing between kubelet and kube-proxy that causes this.
</details>

### 4.2 Fix it with preStop

**Do**: add a preStop hook to the container, then repeat 4.1.
```yaml
lifecycle:
  preStop:
    exec: { command: ["sleep", "5"] }
```

**Predict**: does it work?

<details><summary>Answer</summary>

It doesn't: the image is distroless, so there is no `sleep` binary. The hook fails (you'll see a `FailedPreStopHook` event), and Kubernetes goes straight on to SIGTERM.

Use the built-in sleep action instead. It needs no binary and is on by default since Kubernetes 1.30:
```yaml
lifecycle:
  preStop:
    sleep: { seconds: 5 }
```
Now the pod keeps serving for 5 s while the endpoints update, and only then gets SIGTERM. The errors should disappear.

The other way is to do the wait in Go: on SIGTERM, fail readiness and wait a few seconds before `Shutdown`. That costs code in every service, though.
</details>

### 4.3 Grace period vs our shutdown timeout

**Do**: read the shutdown code in `services/booking/cmd/booking/main.go`: stop workers, wait for them, `Shutdown` with 15 s, close Kafka. Set `terminationGracePeriodSeconds: 10` with the 5 s preStop sleep from 4.2.

**Predict**: in the worst case, how long can booking's shutdown take after SIGTERM? What happens if that is longer than what's left of the grace period?

<details><summary>Answer</summary>

Up to about 15 s for `Shutdown`, plus the time workers need to finish their current batch. The grace period starts **before** preStop, so with 10 s and a 5 s preStop the app has only 5 s left. After that, SIGKILL.

A SIGKILL is *safe* for our data, because every step is a transaction, and the re-driver and consumers retry. But it isn't *clean*: in-flight requests are cut, and the Kafka client doesn't leave the group (see 5.3).

The rule: `terminationGracePeriodSeconds` ≥ preStop + the app's shutdown timeout + a margin. With the defaults here: 5 + 15 + 5 → 25–30 s, so the default 30 is just enough.
</details>

### 4.4 A hard kill in the middle of a saga

**Do**: with booking at 2 replicas, create a few bookings and pay some (via the dev endpoint through `kubectl port-forward svc/booking 8082:8080`). Then `kubectl delete pod <booking pod> --grace-period=0 --force` straight away.

**Predict**: can a booking be left stuck in a non-final state forever?

**Check**: after a minute, `select status, count(*) from bookings group by 1` in the booking DB.

<details><summary>Answer</summary>

It can't stay stuck. Any booking whose step was cut is picked up by the re-driver on the other pod (`SKIP LOCKED`, `docs/adr/saga.md`), and holds that are never confirmed are freed by inventory's sweeper.

This is the Phase 2 exit test (`loadtest/chaos/`), done with Kubernetes instead of `docker compose kill`.

One caveat: with `DEV_FAKE_PAYMENTS=true`, payments live in the pod's memory and die with it (see `loadtest/chaos/README.md`).
</details>

### 4.5 PodDisruptionBudget and drain

**Do**: add a PDB for inventory and drain a node:
```yaml
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: { name: inventory }
spec:
  minAvailable: 2
  selector: { matchLabels: { app: inventory } }
```
```bash
kubectl get pods -o wide -l app=inventory          # pick a node that runs 2 of the 3
kubectl drain <node> --ignore-daemonsets --delete-emptydir-data
```

**Predict**: are both inventory pods on that node evicted at once?

<details><summary>Answer</summary>

They are not. The eviction API refuses the second eviction until a replacement is Ready elsewhere ("Cannot evict pod as it would violate the pod's disruption budget"), and `drain` retries.

Try `minAvailable: 3` with 3 replicas: the drain then never finishes. That is a classic way to block node upgrades.

Run `kubectl uncordon <node>` afterwards.
</details>

---

## 5. Kafka consumer groups vs replicas

Run a single-node Redpanda in the cluster with the same flags as compose (`redpanda.yaml`):
```yaml
apiVersion: v1
kind: Service
metadata: { name: redpanda }
spec:
  clusterIP: None
  selector: { app: redpanda }
  ports: [{ name: kafka, port: 9092 }]
---
apiVersion: apps/v1
kind: StatefulSet
metadata: { name: redpanda }
spec:
  serviceName: redpanda
  replicas: 1
  selector: { matchLabels: { app: redpanda } }
  template:
    metadata: { labels: { app: redpanda } }
    spec:
      containers:
        - name: redpanda
          image: docker.redpanda.com/redpandadata/redpanda:v24.2.7
          args:
            - redpanda
            - start
            - --mode=dev-container
            - --smp=1
            - --memory=512M
            - --kafka-addr=0.0.0.0:9092
            - --advertise-kafka-addr=redpanda-0.redpanda:9092
          ports: [{ containerPort: 9092 }]
          volumeMounts: [{ name: data, mountPath: /var/lib/redpanda/data }]
  volumeClaimTemplates:
    - metadata: { name: data }
      spec: { accessModes: [ReadWriteOnce], resources: { requests: { storage: 1Gi } } }
```
```bash
kubectl apply -f redpanda.yaml && kubectl rollout status statefulset/redpanda
alias rpk='kubectl exec -i redpanda-0 -- rpk'
for t in inventory.events booking.events payment.events; do rpk topic create $t $t.dlq -p 3 -r 1; done
```
Add `KAFKA_BROKERS: redpanda-0.redpanda:9092` to inventory and booking. Deploy notification too: it needs `KAFKA_BROKERS`, its own database and migration Job, `SMTP_ADDR`, and `USER_URL: http://user:9090`. Without the user service running it still starts, but every email fails its address lookup and ends in `booking.events.dlq`. Mailpit is fine as a plain Deployment plus Service.

To generate traffic, port-forward inventory and booking and reuse the `buy` / `pay` helpers from `practice/practice_kafka.md`.

### 5.1 More replicas than partitions

**Do**: scale `inventory` to 1, 2, 3 and then 4 replicas. After each step, wait until rollout status is done, then run `rpk group describe inventory`.

**Predict**: how many members of the `inventory` group own partitions at each step? What do the others do?

**Check**: the `MEMBER-ID` / `CLIENT-ID` / `HOST` columns, one row per partition of `booking.events`.

<details><summary>Answer</summary>

At 1, 2 and 3 replicas every member owns at least one partition (3, then 2+1, then 1+1+1). At 4 replicas one member owns nothing: `booking.events` has 3 partitions.

The idle pod still serves HTTP and runs the sweeper and the outbox relay, so it isn't useless. It just adds nothing to *consuming*.

Replicas scale HTTP and the `SKIP LOCKED` workers. Partitions cap the consumer parallelism.
</details>

### 5.2 Booking reads two topics

**Do**: scale `booking` to 5 and run `rpk group describe booking`.

**Predict**: does one replica sit idle, as in 5.1?

<details><summary>Answer</summary>

No replica sits idle. The `booking` group consumes `payment.events` **and** `inventory.events`: 6 partitions in all. The group balancer spreads all 6 over the 5 members, so one member gets 2 and none is idle. A 7th replica would be idle.

The cap is the number of partitions of *all the topics the group reads*, not of one topic.
</details>

### 5.3 Graceful vs forced: how long partitions are orphaned

**Do**: with inventory at 3 replicas, run `watch -n1 'kubectl exec redpanda-0 -- rpk group describe inventory'` in one terminal. In another:
1. `kubectl delete pod <one inventory pod>` (graceful);
2. later, `kubectl delete pod <another> --grace-period=0 --force`.

Produce some traffic each time, for example by cancelling paid bookings, so `booking.events` gets messages for inventory.

**Predict**: for each case, how long until the dead pod's partition gets a new owner? What happens to the messages on that partition in the meantime?

<details><summary>Answer</summary>

- **Graceful:** about a second. `eventbus`'s close function closes the franz-go client, which leaves the group, and the group rebalances at once.
- **Forced:** the broker only notices when the member's session times out. franz-go's default `SessionTimeout` is 45 s. Until then, that partition's lag grows and nobody consumes it; you can see it in the `LAG` column.

Messages that were read but not committed are delivered again to the new owner, and `processed_messages` makes that harmless.

This is the Kafka side of 4.3: a too-short grace period turns every deploy into a 45-second consumer stall for some keys.
</details>

### 5.4 Rolling updates and rebalances

**Do**: `kubectl rollout restart deploy/booking` (3 replicas) while traffic runs. Watch `rpk group describe booking` and booking's logs.

**Predict**: how many rebalances happen? Do any messages get handled twice? Does any booking end up wrong?

<details><summary>Answer</summary>

Roughly two rebalances per replaced pod, one when the new pod joins and one when the old pod leaves, so about 6 in all.

franz-go's default balancer is cooperative-sticky, so only the moved partitions pause, not all of them. Our consumer uses `BlockRebalanceOnPoll`: a rebalance waits until the current batch is handled and committed, which keeps redeliveries rare. Any that happen are skipped by `processed_messages`.

No booking ends up wrong. If you see a `HandleEvent` error in the logs, that's a real bug.
</details>

### 5.5 Autoscaling a consumer

**Do**: no cluster work. Suppose `booking.events` gets a burst and the `notification` lag climbs to 50 000. Your HPA scales notification on CPU from 2 to 10 pods.

**Predict**: does the lag drain faster with 10 pods than with 3? What would you scale on instead, and what is the cap?

<details><summary>Answer</summary>

It doesn't drain faster: only 3 pods can own a partition of `booking.events`, so pods 4 to 10 sit idle. CPU is also the wrong signal for a consumer that mostly waits on SMTP.

Scale on **consumer lag**, for example KEDA's Kafka scaler, with `maxReplicaCount` = partitions. To go further, add partitions, which costs key ordering (see `practice_kafka.md` 2.2), or make each consumer faster, for example by batching sends or using more workers per partition with per-key ordering.
</details>

---

## 6. NetworkPolicy for inventory's internal port 9090

Port 9090 serves `ConfirmHold`, `ReleaseHold` and `GetHold`. Only booking should be able to call it. Today any pod can:

```bash
kubectl run probe --rm -i --restart=Never --image=curlimages/curl -- \
  curl -s --max-time 3 -X POST http://inventory:9090/inventory.v1.InventoryService/GetHold \
  -H 'Content-Type: application/json' -d '{"hold_id":"00000000-0000-0000-0000-000000000000"}'
```
A JSON error such as `{"code":"not_found",...}` means you reached it. A timeout or empty output means you were blocked.

### 6.1 Allow only booking on 9090

**Do**: apply this policy:
```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: inventory-internal }
spec:
  podSelector: { matchLabels: { app: inventory } }
  policyTypes: [Ingress]
  ingress:
    - from: [{ podSelector: { matchLabels: { app: booking } } }]
      ports: [{ port: 9090 }]
```
Then run the `probe` pod again, curl the **public** API through `kubectl port-forward svc/inventory 8080:8080`, and do a purchase through booking.

**Predict**
1. Is the probe pod blocked on 9090?
2. Does booking still reach inventory?
3. Does the public API on 8080 still work, from other pods and through port-forward?
4. Do the kubelet's probes still pass?

**Check**: the probe pod, `kubectl get pods` (READY and RESTARTS), and a curl from another pod to `http://inventory:8080/healthz`.

<details><summary>Answer</summary>

1. On k3d, yes: the probe pod times out.
2. Booking works.
3. Port 8080 from other pods is now **also blocked**. Once *any* Ingress policy selects a pod, all ingress not allowed by some policy is denied, so you must allow 8080 explicitly. Add a second rule `- ports: [{ port: 8080 }]` with no `from`, so any source can reach it.

   Port-forward works anyway, because it enters through the kubelet, not the pod network.
4. Kubelet probes generally still pass: most policy implementations always allow traffic from the pod's own node.

On **kind**, enforcement depends on the version. Older kind versions' default CNI (kindnet) ignored NetworkPolicy completely, so the policy was accepted and silently did nothing. Recent versions enforce it. If nothing changes, that's the reason; install Calico, or use k3d.
</details>

### 6.2 A label is not an identity

**Do**: run the probe again, this time with the booking label:
```bash
kubectl run probe --labels app=booking --rm -i --restart=Never --image=curlimages/curl -- \
  curl -s --max-time 3 -X POST http://inventory:9090/inventory.v1.InventoryService/GetHold \
  -H 'Content-Type: application/json' -d '{"hold_id":"00000000-0000-0000-0000-000000000000"}'
```

**Predict**: blocked or not?

<details><summary>Answer</summary>

It is not blocked. NetworkPolicy trusts pod labels, and anyone who can create pods in the namespace can wear any label.

Real protection takes several layers:
- RBAC, so only CI can create pods in `ticketrush`;
- policies that also match on `namespaceSelector`;
- a dedicated ServiceAccount per service;
- and for identity-based authorization, mTLS from a service mesh (Istio, Linkerd), or a token checked by the gRPC server.

Write down which of those fits Phase 5 (EKS).
</details>

### 6.3 Default deny, then fix DNS

**Do**: apply a namespace-wide default deny for both directions:
```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: { name: default-deny }
spec:
  podSelector: {}
  policyTypes: [Ingress, Egress]
```
Then `kubectl rollout restart deploy/booking`.

**Predict**: what's the first thing to break in the new booking pods, and what error do they log?

**Check**: `kubectl logs deploy/booking` and `kubectl get pods`.

<details><summary>Answer</summary>

DNS breaks first: egress to kube-dns (UDP/TCP 53 in `kube-system`) is denied. Booking's startup ping to `postgres` fails with a lookup error, and the pod crash-loops.

Fixing it means writing the **allow list for the whole call graph**:
- every pod → kube-dns on port 53;
- booking → postgres:5432, inventory:9090 and redpanda:9092;
- inventory → postgres and redpanda;
- notification → postgres, redpanda and mailpit:1025;
- catalog → postgres and redis.

Drawing that graph is the exercise. Compare it with `docs/diagrams/` and the services table at the top.
</details>

---

## 7. Reading

### In this repo

- `services/*/cmd/*/main.go`: the startup ping, signal handling and shutdown order. Read the comments about why the deferred calls are in that order.
- `docs/adr/saga.md` and `loadtest/chaos/README.md`: why a killed pod can't leave a booking stuck.
- `pkg/eventbus` and `pkg/consume`: what closing does on shutdown (leaving the group, uncommitted offsets).
- `docker-compose.yml`: every exercise above is a translation of something compose already does.

### Kubernetes docs

- Pod lifecycle and termination: https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/#pod-termination
- Liveness, readiness and startup probes: https://kubernetes.io/docs/tasks/configure-pod-container/configure-liveness-readiness-startup-probes/
- Container lifecycle hooks (preStop, including the `sleep` action): https://kubernetes.io/docs/concepts/containers/container-lifecycle-hooks/
- StatefulSets: https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/
- Jobs: https://kubernetes.io/docs/concepts/workloads/controllers/job/
- Network policies: https://kubernetes.io/docs/concepts/services-networking/network-policies/
- Disruptions and PDBs: https://kubernetes.io/docs/concepts/workloads/pods/disruptions/
- k3d: https://k3d.io/ · kind: https://kind.sigs.k8s.io/
- CloudNativePG (the Phase 3 Postgres operator): https://cloudnative-pg.io/documentation/current/

### Questions to answer in your own words

1. Why does liveness checking the database make an outage worse?
2. Why can't the Go code alone fix the errors in 4.1, and what does the preStop sleep buy?
3. Why are migrations a Job and not part of the service's startup, and what has to happen when the Job fails?
4. What does a StatefulSet give Postgres that a Deployment with a PVC doesn't, and what does it *not* give?
5. Booking at 10 replicas: what scales with it (HTTP, re-driver, relay, consumer), and what's capped by partitions?
6. What does the NetworkPolicy on 9090 protect against, and what doesn't it protect against?

---

## 7. Rewrite the real manifests

`deploy/k8s` holds the finished setup. To practise, delete one file, write it again from memory, and compare with `git diff`. Easy to hard:

1. `base/catalog/service.yaml`
2. `data/redis/deployment.yaml`, with its probe
3. `base/inventory/deployment.yaml`: two ports, both probes, `preStop`
4. `base/catalog/hpa.yaml` and `pdb.yaml`
5. `migrations/catalog.yaml`, with the ConfigMap in `services/catalog/db/kustomization.yaml`
6. `overlays/local/apps/network-policy.yaml`

Check each one with `kubectl diff -k deploy/k8s/overlays/local/apps` (or `data`, `migrations`), then `deploy/k8s/up.sh` and `deploy/k8s/smoke.sh`.

### Questions still open

Answer these before trying them:

1. Why is `replicas: 2` a bad idea for our Redis?
2. Delete the Redis pod. Does catalog crash? What happens to the gateway's rate limits?
3. Exercise 1.1: delete `postgres-0`. Is the data still there? (Use the StatefulSet from section 1 in its own namespace; the real setup uses an operator.)
4. With 2 replicas, `maxUnavailable: 25%` and `maxSurge: 25%`: how many pods may exist during a rollout, and how many must be available?
5. Why does `/healthz` not check the database?
6. A pod says `1/1 Running`, but every request fails with `relation "events" does not exist`. What was skipped?
7. Why does deleting the `catalog` HPA not bring the pods back to 2?
