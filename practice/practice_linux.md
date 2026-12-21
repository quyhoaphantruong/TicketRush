# Linux practice: TicketRush

Hands-on Linux exercises on the running TicketRush stack. Each one has three parts:

- **Do**: the commands to run.
- **Predict**: write your answer down *before* you run anything.
- **Check**: how to see what really happened. The expected answer is folded under "Answer".

## Setup

```bash
cd ~/Documents/TicketRush
DEV_FAKE_PAYMENTS=true docker compose --profile app up -d inventory catalog booking notification web redpanda-console
```

| Service | Host ports | Inside the compose network |
|---|---|---|
| inventory | 8080 (REST), 9090 (connect/gRPC, h2c + HTTP/1.1) | `inventory:8080`, `inventory:9090` |
| catalog | 8081 | `catalog:8080` |
| booking | 8082 | `booking:8080` |
| notification | 8086 (`/healthz`) | `notification:8080` |
| Postgres | 5432 | `postgres:5432` |
| Redpanda (Kafka) | 19092 | `redpanda:9092` |

Facts the exercises depend on:
- **Signals:** every Go service handles SIGINT/SIGTERM with `signal.NotifyContext`. It then stops its workers and calls `Shutdown`, waiting up to 15 s (notification: 10 s) for in-flight requests.
- **Logs:** JSON lines from `log/slog` on stdout, with fields `time`, `level`, `msg` and often `component`, `booking_id`, `hold_id`, `err`. There is **no per-request access log**.
- **Images:** distroless and non-root. There is no shell, `ps`, `curl` or `sleep` inside.
- **Compose:** sets no `stop_grace_period`, so Docker's default stop timeout (10 s) applies.
- **Host tools:** `ss`, `lsof`, `tcpdump`, `nsenter`, `strace`, `perf`, `pidstat`, `vmstat` and `iostat` are installed. `htop` and `hey` are not: `sudo apt install htop`, and `go install github.com/rakyll/hey@latest`.
- **sudo:** many commands need it (namespaces, tcpdump, perf, dmesg).

Helpers used below:
```bash
cid()  { docker compose ps -q "$1"; }                      # full container ID
hpid() { docker inspect -f '{{.State.Pid}}' "$(cid "$1")"; } # the service's PID on the host
EV=00000000-0000-0000-0000-000000000001
newid() { cat /proc/sys/kernel/random/uuid; }
```

---

## 1. Processes and signals

### 1.1 Where is booking, really?

**Do**
```bash
P=$(hpid booking); echo "host PID $P"
ps -o pid,ppid,user,rss,etime,cmd -p $P
ps -o pid,cmd -p $(ps -o ppid= -p $P)
sudo ls -l /proc/$P/exe; sudo cat /proc/$P/status | grep -E 'NSpid|Uid|VmRSS|Threads'
```

**Predict**
1. What is booking's PID inside its container, and outside?
2. Which user runs it on the host?
3. What is its parent process on the host?
4. Roughly how many threads does a Go service have when idle?

**Check**: the `NSpid` line shows both PIDs, host first. `Uid` shows the user.

<details><summary>Answer</summary>

1. `NSpid: <host pid> 1`: it is PID 1 in its own PID namespace, and an ordinary PID on the host.
2. UID 65532, distroless's `nonroot`. On the host it shows as a number, because no such user exists there.
3. The parent is a `containerd-shim-runc-v2` process, not `dockerd`. The shim keeps containers alive if the Docker daemon restarts.
4. About 8 to 15 threads: Go's runtime threads (GC, sysmon, the netpoller) plus threads blocked in syscalls. `GOMAXPROCS` limits only the threads *running Go code* at once, not the total.
</details>

### 1.2 SIGTERM vs SIGKILL

**Do**: in one terminal, `docker compose logs -f booking`. In another:
```bash
time docker compose stop booking                  # sends SIGTERM, then SIGKILL after 10 s
docker inspect -f 'exit={{.State.ExitCode}}' "$(cid booking)"
DEV_FAKE_PAYMENTS=true docker compose up -d booking
time docker compose kill booking                  # sends SIGKILL straight away
docker inspect -f 'exit={{.State.ExitCode}}' "$(cid booking)"
DEV_FAKE_PAYMENTS=true docker compose up -d booking
```

**Predict**: what does booking log in each case? How long does each command take? What are the two exit codes?

<details><summary>Answer</summary>

- **`stop`:** booking logs `shutting down`, and the workers stop, each logging its own "stopped" message. The command takes well under a second, because there are no in-flight requests to wait for. The exit code is **0**: the program returned normally.
- **`kill`:** booking logs nothing at all, because SIGKILL can't be caught. The exit code is **137** = 128 + 9 (SIGKILL).

After a kill, nothing is lost. Every saga step is a database transaction, Kafka offsets were only committed after success, and the re-driver picks up what was in flight.
</details>

### 1.3 The 10-second race

**Do**: no command. Docker sends SIGKILL 10 s after SIGTERM (no `stop_grace_period` in compose). Read booking's shutdown in `services/booking/cmd/booking/main.go`.

**Predict**: is there a case where `docker compose stop booking` ends with exit code 137 even though the code handles SIGTERM? What would you change?

<details><summary>Answer</summary>

There is. Booking waits up to **15 s** for in-flight requests, but Docker kills it at **10 s**. A slow request, for example one stuck on an inventory call that is being retried, can make the shutdown run past 10 s, and it ends with exit code 137.

Fix it with `stop_grace_period: 20s` on the service in compose. That's the same rule as Kubernetes' `terminationGracePeriodSeconds` (see `practice_k8s.md` 4.3): the grace period must be longer than the app's own shutdown timeout.
</details>

### 1.4 PID 1 and signals

**Do**
```bash
docker compose kill -s SIGINT catalog; sleep 1; docker compose ps -a catalog    # Go handles SIGINT
docker compose up -d catalog

docker run -d --name pid1-plain busybox sleep 300
docker run -d --name pid1-init --init busybox sleep 300
time docker stop pid1-plain
time docker stop pid1-init
docker inspect -f '{{.Name}} exit={{.State.ExitCode}}' pid1-plain pid1-init
docker rm pid1-plain pid1-init
```

**Predict**
1. What does SIGINT do to catalog?
2. `sleep` has no SIGTERM handler. Normally SIGTERM's *default* action kills a process, but the kernel never applies a default action to PID 1 of a namespace. Given that, how long does each `docker stop` take, and with which exit codes?

<details><summary>Answer</summary>

1. SIGINT shuts catalog down cleanly with exit code 0: `signal.NotifyContext` handles it, just like SIGTERM.
2. The two containers behave differently:
   - **`pid1-plain`:** about **10 s**, exit code **137**. `sleep` is PID 1, the SIGTERM is ignored, and Docker falls back to SIGKILL after its timeout.
   - **`pid1-init`:** under a second, exit code **143** (128 + 15). `--init` makes `tini` PID 1. tini forwards SIGTERM to `sleep`, which is an ordinary PID there, so the default action kills it.

Our Go services don't need `--init`, because they install their own SIGTERM handler; the PID-1 rule only drops *default* actions.

A side note: Go programs also ignore SIGUSR1 by default, as PID 1 or not. The Go runtime catches it and does nothing unless you call `signal.Notify` for it. Try `docker compose kill -s SIGUSR1 catalog`: it keeps running.
</details>

### 1.5 Freeze a process with SIGSTOP

**Do**
```bash
sudo kill -STOP $(hpid inventory)
time curl -s --max-time 5 -o /dev/null -w '%{http_code}\n' localhost:8080/healthz
ss -tn state syn-recv '( sport = :8080 )'; ss -ltn '( sport = :8080 )'
docker compose ps inventory
sudo kill -CONT $(hpid inventory)
```

**Predict**
1. Does curl get "connection refused", or does it hang?
2. Does Docker notice that the process is stopped?
3. What happens to the requests queued meanwhile once you send SIGCONT?

**Check**: the `ss -ltn` line. While the process is stopped, its `Recv-Q` counts connections the kernel accepted that nobody has taken yet.

<details><summary>Answer</summary>

1. Curl **hangs** and times out with code `000`. It doesn't get "connection refused": the kernel finishes the TCP handshake and queues the connection in the listen backlog, even though the process is frozen. `Recv-Q` on the listening socket rises.
2. Docker doesn't notice: the container stays "Up". A frozen process looks alive to anything that only checks the process exists.

   That is why health checks must make a *request with a timeout*. A Kubernetes liveness probe would fail here and restart the pod.
3. After SIGCONT, the queued connections are served, unless their clients have already given up.

`docker compose pause` uses the cgroup freezer and has the same effect. You used it on Redpanda in `practice_kafka.md` 5.2.
</details>

### 1.6 Watch what a process does with strace

**Do**
```bash
sudo strace -f -tt -e trace=network,epoll_pwait -p $(hpid inventory) 2>&1 | head -40 &
curl -s localhost:8080/healthz; sleep 1; wait
```

**Predict**: which syscalls show the HTTP request arriving and the answer going out? Which thread waits for network events?

<details><summary>Answer</summary>

- `epoll_pwait` returns: Go's netpoller is woken by the kernel.
- `accept4` takes the new connection.
- `read` / `recvfrom` gets the request; `write` / `sendto` sends the response.

They often show on *different* threads (the `[pid N]` prefix), because goroutines move between OS threads. Even when idle you'll also see periodic wakeups: the sweeper and the relay ticking every 500 ms to 5 s.
</details>

---

## 2. Networking

### 2.1 Who listens where?

**Do**
```bash
sudo ss -ltnp | grep -E ':(8080|8081|8082|8086|9090|5432|19092)\b'
sudo nsenter -t $(hpid inventory) -n ss -ltn
sudo lsof -nP -iTCP:9090 -sTCP:LISTEN
```

**Predict**: on the host, which *process* owns port 8080? Inside inventory's network namespace, what address does it listen on?

<details><summary>Answer</summary>

On the host, `docker-proxy` owns ports such as 8080, or nothing shows for some ports when Docker uses only iptables/nft DNAT rules. Inventory itself isn't in the host's network namespace at all.

Inside the namespace, `nsenter -n` shows the Go process on `*:8080` and `*:9090` (from `":" + port`).

Two network namespaces, two different answers to "who listens on 8080". `nsenter -n` lets you run the *host's* `ss` inside the container's namespace, which matters for distroless images: they have no `ss` of their own.
</details>

### 2.2 Connections between services

**Do**: buy a seat in the UI (http://localhost:5173), then:
```bash
sudo nsenter -t $(hpid booking) -n ss -tnp state established
sudo nsenter -t $(hpid postgres) -n ss -tn state established '( sport = :5432 )' | wc -l
```

**Predict**: which remote ports does booking hold open connections to? Roughly how many connections does Postgres have, and why so many?

<details><summary>Answer</summary>

Booking holds connections to `5432` (Postgres, through its pgx pool), `9090` (inventory, an HTTP/2 connection reused for every call) and `9092` (Redpanda: one for the producer, and one or more for the consumer group, including the group coordinator).

Postgres has dozens of connections, because each service keeps a pool. Compare with `select count(*), application_name from pg_stat_activity group by 2`. This is why `max_connections=200` in compose, and why PgBouncer or RDS Proxy appear later.
</details>

### 2.3 curl the internal API: HTTP/1.1 vs h2c

**Do**
```bash
body='{"hold_id":"00000000-0000-0000-0000-000000000000"}'
curl -si -X POST localhost:9090/inventory.v1.InventoryService/GetHold -H 'Content-Type: application/json' -d "$body"
curl -si --http2-prior-knowledge -X POST localhost:9090/inventory.v1.InventoryService/GetHold -H 'Content-Type: application/json' -d "$body"
curl -si --http2 -X POST localhost:9090/inventory.v1.InventoryService/GetHold -H 'Content-Type: application/json' -d "$body" -o /dev/null -w '%{http_version}\n'
curl -si --http2-prior-knowledge localhost:8080/healthz -o /dev/null -w '%{http_version}\n'
```

**Predict**: which HTTP version does each call use? Does port 8080 speak h2c?

<details><summary>Answer</summary>

1. The first call uses HTTP/1.1, and gets `404` with `{"code":"not_found","message":"hold not found"}`. That is the Connect protocol: a unary call is a plain POST with JSON.
2. `--http2-prior-knowledge` uses HTTP/2 over cleartext (h2c) straight away, and gets the same answer.
3. `--http2` on `http://` asks for an *Upgrade* from HTTP/1.1. Go's server doesn't do the Upgrade dance, so it answers in 1.1.
4. Port 8080 is HTTP/1.1 only: the h2c request fails, and curl exits with code 56 (failure receiving data). Only the internal server sets `Protocols.SetUnencryptedHTTP2(true)` (see `services/inventory/cmd/inventory/main.go`).

gRPC clients use h2c "prior knowledge" exactly like case 2.
</details>

### 2.4 Kafka on the wire with tcpdump

**Do**: capture in Redpanda's network namespace while you cancel a paid booking in the UI:
```bash
sudo nsenter -t $(hpid redpanda) -n tcpdump -i any -nn -s0 -A 'tcp port 9092 and greater 200' 2>/dev/null | grep -a -E 'BookingCancelled|booking\.events|inventory' | head
```
And a second capture, without `-A`, to see the packet rhythm:
```bash
sudo nsenter -t $(hpid redpanda) -n tcpdump -i any -nn 'tcp port 9092' -c 60
```

**Predict**
1. Can you read the event JSON in the capture?
2. With no traffic at all, how often do packets still flow, and why?
3. Which IP addresses talk to Redpanda?

<details><summary>Answer</summary>

1. Yes. There's no TLS, and the message value is the JSON envelope, so `BookingCancelled` and the payload are readable in the *Produce* request (from booking's relay) and in the *Fetch* responses (to inventory and notification). Remember this for Phase 5: turn on TLS for MSK.
2. Packets keep flowing all the time: consumers send **Fetch** requests that wait up to a few hundred ms (long polling), and group members send **Heartbeats**. A Kafka client is never truly idle.
3. The containers' IPs on the compose network (`docker network inspect ticketrush_default`), one per service that produces or consumes.
</details>

### 2.5 DNS inside the compose network

**Do**
```bash
sudo nsenter -t $(hpid booking) -n -m cat /etc/resolv.conf 2>/dev/null || docker inspect -f '{{.ResolvConfPath}}' "$(cid booking)" | xargs sudo cat
docker run --rm --network ticketrush_default busybox nslookup inventory
```

**Predict**: which DNS server does booking use? What does `inventory` resolve to?

<details><summary>Answer</summary>

Booking uses `nameserver 127.0.0.11`, Docker's embedded DNS inside each container's network namespace. `inventory` resolves to the inventory container's IP on `ticketrush_default`.

If you scale a service (`--scale catalog=2`), the name returns several IPs, which is simple DNS round-robin. Kubernetes Services use a virtual IP instead.

(`nsenter -m` enters the mount namespace too, so `cat` reads the container's own `/etc/resolv.conf`. Without `-m` it reads the host's.)
</details>

---

## 3. Containers are namespaces and cgroups

### 3.1 List the namespaces

**Do**
```bash
P=$(hpid booking)
sudo ls -l /proc/$P/ns
sudo ls -l /proc/self/ns
sudo lsns -p $P
```

**Predict**: which namespaces differ from your shell's? Is there a user namespace or a time namespace?

<details><summary>Answer</summary>

These differ: `mnt`, `uts`, `ipc`, `net`, `pid` and `cgroup`.

The `user` and `time` namespaces are the **same** as the host's. Docker doesn't use user namespaces by default, so UID 65532 in the container *is* UID 65532 on the host, and root in a container is root on the host. That is why "non-root in the image" (distroless `nonroot`) matters.
</details>

### 3.2 Debugging a distroless container

**Do**
```bash
docker compose exec booking sh
docker run --rm -it --pid=container:$(cid booking) --network=container:$(cid booking) busybox sh -c 'ps; ls -l /proc/1/root/; cat /proc/1/environ | tr "\0" "\n" | grep -v PASSWORD'
sudo nsenter -t $(hpid booking) -n -p -m ls /
```

**Predict**
1. What does `exec sh` say?
2. In the busybox container, which processes does `ps` show?
3. Is booking's filesystem visible?

<details><summary>Answer</summary>

1. `exec sh` fails: `exec: "sh": executable file not found in $PATH`.
2. The busybox container **joins** booking's PID and network namespaces. `ps` shows booking as PID 1, plus busybox's own processes.
3. Booking's filesystem is visible as `/proc/1/root/`: the binary, `/etc/passwd`, CA certificates and nothing else. `environ` shows the env vars, including `DATABASE_URL` with its password. Anyone who can do this can read your secrets.

The `nsenter -m` line runs the *host's* `ls` inside booking's mount namespace.

`kubectl debug` with an ephemeral container is the Kubernetes version of the busybox trick.
</details>

### 3.3 Find the cgroup

**Do**
```bash
P=$(hpid booking)
cat /proc/$P/cgroup
CG=/sys/fs/cgroup$(cut -d: -f3 /proc/$P/cgroup)
cat $CG/memory.max $CG/memory.current $CG/cpu.max $CG/pids.current
docker stats --no-stream "$(cid booking)"
```

**Predict**: what are `memory.max` and `cpu.max` right now? Does `memory.current` match `VmRSS` from 1.1?

<details><summary>Answer</summary>

`memory.max` is `max` and `cpu.max` is `max 100000`: there are no limits, because compose sets none.

`memory.current` is usually **larger** than RSS. It includes the page cache the container caused and kernel memory, and it is the number `docker stats` shows. The OOM killer acts on the cgroup's own number, not on RSS.
</details>

### 3.4 Make it OOM

**Do**: limit booking to 12 MB, then put it under load:
```bash
docker update --memory 12m --memory-swap 12m "$(cid booking)"
CG=/sys/fs/cgroup$(cut -d: -f3 /proc/$(hpid booking)/cgroup); cat $CG/memory.max
for i in $(seq 1 300); do curl -s -o /dev/null "localhost:8082/api/v1/bookings" -H "X-User-ID: $(newid)" & done; wait
docker inspect -f 'OOMKilled={{.State.OOMKilled}} exit={{.State.ExitCode}} status={{.State.Status}}' "$(cid booking)"
cat $CG/memory.events 2>/dev/null; sudo dmesg | grep -i -E 'oom|killed process' | tail -3
```
Afterwards: `docker update --memory 0 --memory-swap -1 "$(cid booking)"`, or just `DEV_FAKE_PAYMENTS=true docker compose up -d --force-recreate booking`.

**Predict**
1. Does Go return an error such as "out of memory"?
2. Which signal ends the process, and what exit code does it leave?
3. What would `GOMEMLIMIT=10MiB` change?

<details><summary>Answer</summary>

If 300 concurrent requests push booking past 12 MB, the kernel's OOM killer sends **SIGKILL**. There is no Go error, no log line and no shutdown. You get `OOMKilled=true exit=137`, and `memory.events` shows `oom_kill 1`. If booking survives, raise the load or lower the limit: predicting the threshold is part of the exercise.

`GOMEMLIMIT` makes the Go GC work harder as the heap approaches the limit, so a service under memory pressure slows down instead of being killed. Set it to about 80–90 % of the container limit. Kubernetes memory limits use the same cgroup file.
</details>

### 3.5 CPU throttling

**Do**
```bash
docker update --cpus 0.1 "$(cid inventory)"
CG=/sys/fs/cgroup$(cut -d: -f3 /proc/$(hpid inventory)/cgroup); cat $CG/cpu.max
grep throttled $CG/cpu.stat
hey -z 15s -c 20 "http://localhost:8080/api/v1/events/$EV/availability"
grep throttled $CG/cpu.stat
docker update --cpus 0 "$(cid inventory)"
```

**Predict**: what does `cpu.max` say for 0.1 CPU? How does p99 latency change compared with no limit? Do requests fail?

<details><summary>Answer</summary>

`cpu.max` reads `10000 100000`: 10 ms of CPU per 100 ms period.

Under load, `nr_throttled` and `throttled_usec` climb. p99 latency jumps to tens or hundreds of ms, because a request that misses its slice waits for the next period. Requests don't fail, they just get slow.

A CPU limit causes **latency**, not errors. That's why many teams set CPU *requests* in Kubernetes but no CPU *limit*.
</details>

---

## 4. Performance tools under load

Start a load in one terminal and watch from others.
```bash
hey -z 60s -c 50 "http://localhost:8080/api/v1/events/$EV/availability"
```

### 4.1 Where does the time go?

**Do**: while the load runs:
```bash
vmstat 1 5
pidstat -u -r -t -p $(hpid inventory) 1 5 | tail -20
pidstat -u -C postgres 1 5 | tail -15
docker stats --no-stream
```

**Predict**: which one uses more CPU, inventory or Postgres? Is the machine CPU-bound (`us`+`sy` near 100, `r` > number of cores) or waiting on I/O (`wa`)?

<details><summary>Answer</summary>

For the availability read, Postgres usually uses as much CPU as the Go service or more, because every request is a query over the event's 100 tickets. It is spread over one Postgres backend process *per connection*, which is why `pidstat -C postgres` shows many processes.

`wa` stays near 0: the data fits in memory, so this is CPU work, not disk. With `-t`, `pidstat` shows Go's threads sharing the CPU.

If the event had 50 000 seats, this endpoint would be the first place for Redis (catalog already caches with it) or a precomputed count.
</details>

### 4.2 perf top

**Do**: while the load runs, `sudo perf top -p $(hpid inventory)`. Then do the same on one busy Postgres backend: `sudo perf top -p <pid from pidstat>`.

**Predict**: will `perf` show Go function names for inventory? If so, which kinds top the list: JSON encoding, the runtime (GC, scheduler), syscalls, or pgx?

<details><summary>Answer</summary>

It won't show Go function names: you'll see kernel functions (`tcp_*`, `__sys_sendto`, `futex`) by name, but inventory's own frames show as hex addresses or `[unknown]`. The Dockerfiles build with `-ldflags="-s -w"`, which strips the ELF symbol table `perf` reads, to make the image smaller.

To profile it, build a copy without that flag and run it on the host with the same env vars (or rebuild the image). Then you'll typically see a mix of `runtime.*` (scheduling, `mallocgc`, GC marking), `encoding/json` reflection, pgx decoding and kernel network functions. There's no single hot spot: the service is mostly glue between the network and Postgres. The Postgres backends, on the other hand, do have symbols (from the distro package).

For Go-level detail, `net/http/pprof` would be the next tool. The services don't expose it; adding it behind a dev flag makes a good exercise.
</details>

### 4.3 Contention, not CPU

**Do**: 50 users all try to hold the **same** seat at once:
```bash
S=$(curl -s localhost:8080/api/v1/events/$EV/availability | jq -r '[.seats[]|select(.available)][0].seat_id')
seq 1 50 | xargs -P 50 -I{} sh -c "curl -s -o /dev/null -w '%{http_code}\n' -X POST localhost:8080/api/v1/holds \
  -H 'X-User-ID: \$(cat /proc/sys/kernel/random/uuid)' -H \"Idempotency-Key: \$(cat /proc/sys/kernel/random/uuid)\" \
  -H 'Content-Type: application/json' -d '{\"event_id\":\"$EV\",\"seat_ids\":[\"$S\"]}'" | sort | uniq -c
```

**Predict**: how many `201`s? What are the other codes? Is the CPU busy?

<details><summary>Answer</summary>

Exactly one request gets `201`. The other 49 get `409` (`SEAT_TAKEN`). The CPU barely moves.

The requests queue on a **row lock** in Postgres, not on the CPU. You'd see it in `pg_locks` / `pg_stat_activity` (`wait_event_type = Lock`) if you ran the query mid-burst. Tools like `top` can't show lock waits; you need the database's own views.

Release the hold afterwards, or let the sweeper free it.
</details>

---

## 5. JSON logs with jq

```bash
logs() { docker compose logs --no-log-prefix --no-color "$@" 2>/dev/null | jq -Rc 'fromjson? // empty'; }
```
`fromjson?` skips lines that aren't JSON, such as Go panics or other programs' output.

### 5.1 What is each service saying?

**Do**
```bash
logs booking inventory notification | jq -r '[.level, .component // "-", .msg] | @tsv' | sort | uniq -c | sort -rn | head -20
logs booking inventory notification | jq -r 'select(.level=="ERROR" or .level=="WARN") | [.time, .level, .msg, (.err // "")] | @tsv' | tail
```

**Predict**: which `msg` is the most frequent? Are there ERROR lines even though everything works?

<details><summary>Answer</summary>

On an idle stack, startup lines dominate ("listening", "relay started", "consumer started"), plus whatever "booking moved" and email lines your clicks caused. Nothing logs per request.

You probably have a few ERRORs: `publish outbox … terminating connection due to administrator command (SQLSTATE 57P01)`. That is the relay losing its connection when Postgres was recreated. It retried and recovered.

An ERROR in the logs doesn't mean the system is broken. Check whether the *next* lines show recovery before you start debugging.
</details>

### 5.2 Follow one booking across services

**Do**: make a purchase in the UI and cancel it. Copy the booking ID from the URL, then:
```bash
B=<booking id>
logs booking inventory notification | jq -c --arg b "$B" 'select(tostring | contains($b)) | {time, msg, component, from, to, reason}'
```

**Predict**: which services log this booking ID? In what order?

<details><summary>Answer</summary>

Booking logs "booking moved" (`PENDING_PAYMENT → CONFIRMED`, then `→ CANCELLED`). Notification logs the emails it sent. Inventory logs freeing the seats, but only for a *paid* cancellation (`booking_id` is in that log line).

Logs that span services only connect if every service logs the same ID under the same key. A `trace_id` across all of them is what Phase 4's OpenTelemetry adds.
</details>

### 5.3 Durations in slog JSON

**Do**: `logs booking inventory | jq 'select(.msg=="outbox relay started")'`.

**Predict**: what is the value of `interval`, given that the relay ticks every 500 ms?

<details><summary>Answer</summary>

`500000000`. slog's JSON handler writes a `time.Duration` as integer **nanoseconds**. To query it with jq, divide: `.interval/1e9`. Or fix it in the code by logging `interval.String()`.

That's a small cost of structured logs: the producer of a log decides its units, and every consumer must know them.
</details>

### 5.4 Live filtering

**Do**: `docker compose logs -f --no-log-prefix booking | jq -Rc --unbuffered 'fromjson? | select(.level != "INFO")'` in one terminal, then stop inventory for 20 s and start it again.

**Predict**: what does booking warn about while inventory is down? Does anything print once inventory is back?

<details><summary>Answer</summary>

Booking logs warnings or errors only when it actually calls inventory: a booking you create in the UI, or a re-driver step. Kafka consumer fetches don't involve inventory. Once inventory is back, the retried steps succeed and nothing is printed, because successes are INFO.

`--unbuffered` matters: without it, jq buffers its output when piped further, and "live" output appears in bursts.
</details>

---

## 6. Shell scripting

Write each script in `~/tr-scripts/`, not in the repo.

### 6.1 Wait for healthy, with a timeout

**Do**: write `wait-healthy.sh`. It takes URLs as arguments, polls each one's `/healthz` every second, exits 0 when all answer 200, and exits 1 after 60 s while naming the ones that didn't. Test it while `catalog` is stopped.

**Predict**: what does `curl -s url` return as an exit code when the server answers 500? What about when it refuses the connection?

<details><summary>Answer</summary>

- **Server answers 500:** exit code **0**. Curl succeeded in talking HTTP; the status code isn't an error to curl.
- **Connection refused:** exit code **7**.

Use `curl -fsS` (fail on ≥400: exit code 22), or read `-w '%{http_code}'`.

A skeleton:
```bash
#!/usr/bin/env bash
set -euo pipefail
deadline=$((SECONDS + 60))
for url in "$@"; do
  until curl -fsS -o /dev/null --max-time 2 "$url/healthz"; do
    (( SECONDS < deadline )) || { echo "not healthy: $url" >&2; exit 1; }
    sleep 1
  done
done
echo "all healthy"
```
</details>

### 6.2 The pipeline that hides failures

**Do**
```bash
bash -c 'set -e; false | tail -1; echo "still here, status $?"'
bash -c 'set -eo pipefail; false | tail -1; echo "still here"'; echo "exit $?"
bash -c 'set -e; f() { local x=$(false); echo "x=[$x] still here"; }; f'
bash -c 'set -e; f() { local x; x=$(false); echo "unreachable"; }; f'; echo "exit $?"
```

**Predict**: which of the four reach their `echo`?

<details><summary>Answer</summary>

1. **Reaches its echo.** A pipeline's status is the *last* command's (`tail`), so `set -e` doesn't fire.
2. **Stops.** With `pipefail`, the pipeline fails and the script exits 1.
3. **Reaches its echo.** `local x=$(false)` returns `local`'s status (0), which hides the failure.
4. **Stops.** Declaring first and then assigning keeps the failure.

This exact mistake happened in this repo: `go test ./... | tail -3` "passed" while Postgres was down, and a commit went in untested. Always use `set -euo pipefail`, and never pipe a test command into `tail` without `pipefail`.
</details>

### 6.3 Parallel buyers and cleanup with trap

**Do**: write `race.sh N`. It starts N buyers in the background, each with its own user, all trying to hold the same seat. It collects their HTTP codes in a temp dir, prints a summary, and **always** deletes the temp dir: on success, on error, and on Ctrl-C.

**Predict**: with `trap 'rm -rf "$tmp"' EXIT`, is the dir removed on Ctrl-C? On `kill -9` of the script?

<details><summary>Answer</summary>

- **Ctrl-C:** the dir is removed. Bash runs the EXIT trap when it exits because of SIGINT/SIGTERM, as long as the shell is the one receiving the signal.
- **`kill -9`:** the dir is not removed. Nothing runs on SIGKILL, which is exactly like the services in 1.2. Put temp dirs under `/tmp` (or `$XDG_RUNTIME_DIR`), where reboots or tmp cleaners remove them.

Use `wait` to collect the background jobs, and `mktemp -d` for the dir.
</details>

### 6.4 Read the chaos script

**Do**: read `loadtest/chaos/run.sh`.

**Predict**: before running it, list its exit codes and what each means. How does it pass settings in, and how does it find out whether the stack is running?

**Check**: compare with `loadtest/chaos/README.md`.

<details><summary>Answer</summary>

- `0`: every invariant holds.
- `1`: an invariant was violated.
- `2`: it couldn't run, for example because the stack isn't up.

Settings come from env vars with defaults (`PURCHASES`, `CONCURRENCY`, `KILL`, …). Separate exit codes for "test failed" and "test couldn't run" let CI tell a real regression from a broken environment.
</details>

---

## 7. Disks and volumes

### 7.1 Where Postgres's data lives

**Do**
```bash
docker volume ls | grep ticketrush
docker volume inspect ticketrush_pgdata -f '{{.Mountpoint}}'
sudo du -sh "$(docker volume inspect ticketrush_pgdata -f '{{.Mountpoint}}')"/{base,pg_wal}
docker compose exec -T postgres psql -U ticketrush -d postgres -c "select datname, pg_size_pretty(pg_database_size(datname)) from pg_database order by 2 desc"
docker system df -v | head -30
```

**Predict**: which is larger, `base/` (the tables) or `pg_wal/` (the write-ahead log)? About how big is each service's database?

<details><summary>Answer</summary>

On a small dev database, `pg_wal/` is often **larger** than all the data: Postgres keeps at least `min_wal_size` (80 MB by default) of WAL segments, 16 MB each. Each service's database is only around 7–8 MB, mostly the system catalogs. Our own rows are tiny.

`docker system df` shows that images and the build cache take far more disk space than the volumes. `docker builder prune` reclaims the build cache.
</details>

### 7.2 Read-only bind mounts

**Do**
```bash
docker run --rm -v "$PWD/services/inventory/db/migrations:/m:ro" busybox sh -c 'ls /m; touch /m/x'
docker run --rm -v "$PWD/services/inventory/db/migrations:/m" busybox sh -c 'touch /m/x; ls -l /m/x'; ls -l services/inventory/db/migrations/x; rm -f services/inventory/db/migrations/x
```

**Predict**: what does `touch` say with `:ro`? Without `:ro`, who owns the new file on the host?

<details><summary>Answer</summary>

- **With `:ro`:** `touch: /m/x: Read-only file system`. The kernel enforces it at the mount; permissions don't matter.
- **Without `:ro`:** the file is owned by **root** on the host, because busybox runs as root and there's no user namespace (see 3.1). It's the classic "files in my repo owned by root after docker run" problem. Delete it with `rm`; if that fails, use `sudo rm`.

The migrate jobs in compose mount migrations `:ro` for this reason.
</details>

### 7.3 A full disk

**Do**: use a small tmpfs, so nothing real fills up:
```bash
docker run --rm --tmpfs /data:size=5m busybox sh -c 'dd if=/dev/zero of=/data/big bs=1M count=10; echo "dd exit $?"; df -h /data'
docker run --rm --tmpfs /data:size=5m,nr_inodes=100 busybox sh -c 'i=0; while touch /data/f$i 2>/dev/null; do i=$((i+1)); done; echo "files: $i"; df -i /data; df -h /data'
```

**Predict**: in the first, how many MB are written before the failure, and what's the error? In the second, is the disk "full" while `df -h` shows free space?

<details><summary>Answer</summary>

1. About 5 MB is written, then `No space left on device` (ENOSPC), and `dd` exits non-zero.
2. The disk is full: you get about 100 files, then ENOSPC, while `df -h` still shows space free. **Inodes** ran out, not bytes, and `df -i` shows 100 % used. Millions of tiny files, such as a runaway log or a cache directory, can do this.

When Postgres hits ENOSPC on WAL, it **shuts down** to protect your data. That's the reason to alert on disk *before* it's full.
</details>

### 7.4 Deleted, but still using space

**Do**
```bash
mkdir -p ~/tr-scripts && cd ~/tr-scripts
dd if=/dev/zero of=big.log bs=1M count=200 && df -h . | tail -1
( exec 3<big.log; sleep 120 ) &
rm big.log; df -h . | tail -1
sudo lsof -nP +L1 | grep big.log
kill %1; sleep 1; df -h . | tail -1
```

**Predict**: does `df` go down after `rm`? When is the 200 MB actually freed?

<details><summary>Answer</summary>

`df` doesn't go down after `rm`. Removing a file deletes its *name*; the data is freed only when the last open file descriptor closes. `lsof +L1` lists open files with link count 0, which is "deleted but still open". Killing the holder frees the space.

In production this is a log file deleted by a cleanup job while the service still writes to it: the disk fills up, and `du` can't find the space. Docker's own JSON log files in `/var/lib/docker/containers/` grow without limit unless you set log rotation (`max-size`).
</details>

---

## 8. Reading

- `man 7 signal`, `man 7 namespaces`, `man 7 cgroups`, `man 1 nsenter`, `man 8 ss`, `man 8 lsof`, `man 1 strace`
- Kernel docs, cgroup v2 (memory, cpu, io, pids): https://docs.kernel.org/admin-guide/cgroup-v2.html
- Brendan Gregg, "Linux Performance" (the 60-second checklist and the tool maps): https://www.brendangregg.com/linuxperf.html
- Docker, "Run multiple processes / init" and the `--init` flag: https://docs.docker.com/reference/cli/docker/container/run/#init
- `tcpdump` cheat sheet: https://www.tcpdump.org/manpages/tcpdump.1.html
- jq manual: https://jqlang.org/manual/
- Bash pitfalls (`set -e`, pipelines, `local`): https://mywiki.wooledge.org/BashPitfalls
- In this repo: each service's `cmd/<svc>/main.go`, for its signal handling and shutdown order. Also `practice_k8s.md`: every exercise there is one of these Linux mechanisms, driven by Kubernetes.

### Questions to answer in your own words

1. Why does SIGKILL leave exit code 137, and why is it safe for TicketRush's data but not "clean"?
2. Why does a frozen process still accept TCP connections?
3. What makes a container a container: name the namespaces and the cgroup files you looked at.
4. Why is an OOM kill invisible in the application's own logs, and where do you find it instead?
5. A CPU limit vs a memory limit: what does hitting each one look like to a user?
6. `df` says full, `du` can't find the space: name two causes.
