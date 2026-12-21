# pkg: shared Go code

A separate Go module (`github.com/quyhoaphantruong/TicketRush/pkg`), used by the services with a `replace` line, like `api/`:

```
require github.com/quyhoaphantruong/TicketRush/pkg v0.0.0
replace github.com/quyhoaphantruong/TicketRush/pkg => ../../pkg
```

- `outbox/`: the relay. It moves rows from a service's `outbox` table to Kafka, at least once, safe with several pods. See [docs/adr/kafka.md](../docs/adr/kafka.md).
- `consume/`: the consumer loop. It commits an offset only after the handler succeeded, retries with backoff, then sends the message to `<topic>.dlq`. Handlers must be idempotent (dedupe on `EventID`).

## Test

The relay tests use a throwaway database in the docker compose Postgres (`docker compose up -d postgres`) and franz-go's in-process Kafka (`kfake`). The consumer tests only need `kfake`.

```
cd pkg && go test -p 1 ./...
```
