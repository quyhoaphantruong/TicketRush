# ---- Build stage ----------------------------------------------------------
FROM golang:1.27.5-alpine AS build

WORKDIR /src

# Copy only go.mod/go.sum first: this layer (the dependency download) is reused
# from cache until the dependencies change, not on every code change.
# The cache mounts keep downloaded modules and compiled packages between builds
# on this machine, without storing them in the image.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

# CGO_ENABLED=0 gives a fully static binary that needs no libc (required for
# distroless/static). -trimpath drops local paths from the binary; -s -w drop
# the symbol table and debug info to shrink it.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/inventory ./cmd/inventory

# ---- Final stage ----------------------------------------------------------
# Distroless static: only CA certs, tzdata and /etc/passwd. No shell, no package
# manager, so there is very little for an attacker to use and few CVEs to patch.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/inventory /inventory

USER nonroot:nonroot

EXPOSE 8080

# No HEALTHCHECK: distroless has no shell or curl to run one. Kubernetes
# liveness/readiness probes call GET /healthz instead.

ENTRYPOINT ["/inventory"]
