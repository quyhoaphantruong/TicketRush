# Build from the repo root, not this folder: the service imports the shared
# api/ module (replace ../../api in go.mod), which lives outside it.
#
#   docker build -f services/booking/Dockerfile .
#
# Dockerfile.dockerignore next to this file keeps the context to what is needed.

# ---- Build stage ----------------------------------------------------------
FROM golang:1.27.5-alpine AS build

# Same layout as the repo, so ../../api resolves to /src/api.
WORKDIR /src/services/booking

# Copy only go.mod/go.sum first: this layer (the dependency download) is reused
# from cache until the dependencies change, not on every code change.
# The cache mounts keep downloaded modules and compiled packages between builds
# on this machine, without storing them in the image.
COPY api/go.mod api/go.sum /src/api/
COPY pkg/go.mod pkg/go.sum /src/pkg/
COPY services/booking/go.mod services/booking/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY api/gen/ /src/api/gen/
COPY pkg/ /src/pkg/
COPY services/booking/cmd/ ./cmd/
COPY services/booking/internal/ ./internal/

# CGO_ENABLED=0 gives a fully static binary that needs no libc (required for
# distroless/static). -trimpath drops local paths from the binary; -s -w drop
# the symbol table and debug info to shrink it.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/booking ./cmd/booking

# ---- Final stage ----------------------------------------------------------
# Distroless static: only CA certs, tzdata and /etc/passwd. No shell, no package
# manager, so there is very little for an attacker to use and few CVEs to patch.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/booking /booking

USER nonroot:nonroot

# 8080: public REST API. Booking calls inventory (gRPC) and, from Phase 2, payment;
# it serves no internal API of its own.
EXPOSE 8080

# No HEALTHCHECK: distroless has no shell or curl to run one. Kubernetes
# liveness/readiness probes call GET /healthz instead.

ENTRYPOINT ["/booking"]
