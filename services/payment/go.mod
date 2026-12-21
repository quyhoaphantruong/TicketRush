module github.com/quyhoaphantruong/TicketRush/services/payment

go 1.27.5

replace github.com/quyhoaphantruong/TicketRush/api => ../../api

replace github.com/quyhoaphantruong/TicketRush/pkg => ../../pkg

require (
	connectrpc.com/connect v1.21.1
	github.com/go-chi/chi/v5 v5.5.0
	github.com/golang-migrate/migrate/v4 v4.20.1
	github.com/google/uuid v1.6.0
	github.com/jackc/pgx/v5 v5.13.0
	github.com/quyhoaphantruong/TicketRush/api v0.0.0-20261221114227-8a9d9c532bc7
	github.com/quyhoaphantruong/TicketRush/pkg v0.0.0-00010101000000-000000000000
	github.com/stripe/stripe-go/v87 v87.3.0
)

require (
	github.com/jackc/pgerrcode v0.0.0-20220416144525-469b46aa5efa // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/shopspring/decimal v1.5.0 // indirect
	github.com/twmb/franz-go v1.22.4 // indirect
	github.com/twmb/franz-go/pkg/kmsg v1.15.2 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.41.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
