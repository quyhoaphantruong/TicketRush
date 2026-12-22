# Build from the repo root, like the other services:
#
#   docker build -f services/gateway/Dockerfile .
#
# The gateway imports no shared module, but keeping the same layout keeps the
# commands the same everywhere.

# ---- Build stage ----------------------------------------------------------
FROM golang:1.27.5-alpine AS build

WORKDIR /src/services/gateway

COPY services/gateway/go.mod services/gateway/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY services/gateway/cmd/ ./cmd/
COPY services/gateway/internal/ ./internal/

# Static binary for distroless (see services/payment/Dockerfile for the flags).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway

# ---- Final stage ----------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/gateway /gateway

USER nonroot:nonroot

# The only public port in the system (compose publishes it as 8000).
EXPOSE 8080

# No HEALTHCHECK: distroless has no shell or curl. Kubernetes probes call GET /healthz.

ENTRYPOINT ["/gateway"]
