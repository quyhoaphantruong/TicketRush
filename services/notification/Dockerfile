# Build from the repo root, not this folder: the service imports the shared
# api/ and pkg/ modules (replace ../../api and ../../pkg in go.mod), which live outside it.
#
#   docker build -f services/notification/Dockerfile .
#
# Dockerfile.dockerignore next to this file keeps the context to what is needed.

# ---- Build stage ----------------------------------------------------------
FROM golang:1.27.5-alpine AS build

# Same layout as the repo, so ../../api and ../../pkg resolve to /src/api and /src/pkg.
WORKDIR /src/services/notification

# Copy only go.mod/go.sum first: this layer (the dependency download) is reused
# from cache until the dependencies change, not on every code change.
COPY api/go.mod api/go.sum /src/api/
COPY pkg/go.mod pkg/go.sum /src/pkg/
COPY services/notification/go.mod services/notification/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY api/gen/ /src/api/gen/
COPY pkg/ /src/pkg/
COPY services/notification/cmd/ ./cmd/
COPY services/notification/internal/ ./internal/

# Static binary for distroless/static; the email templates are embedded (go:embed).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/notification ./cmd/notification

# ---- Final stage ----------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/notification /notification

USER nonroot:nonroot

# 8080: GET /healthz only. The work comes from Kafka, not HTTP.
EXPOSE 8080

# No HEALTHCHECK: distroless has no shell or curl. Kubernetes probes call GET /healthz.

ENTRYPOINT ["/notification"]
