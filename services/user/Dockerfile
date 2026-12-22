# Build from the repo root, not this folder: the service imports the shared
# api/ module (replace ../../api in go.mod), which lives outside it.
#
#   docker build -f services/user/Dockerfile .
#
# Dockerfile.dockerignore next to this file keeps the context to what is needed.

# ---- Build stage ----------------------------------------------------------
FROM golang:1.27.5-alpine AS build

# Same layout as the repo, so ../../api resolves to /src/api.
WORKDIR /src/services/user

# Copy only go.mod/go.sum first: this layer (the dependency download) is reused
# from cache until the dependencies change, not on every code change.
COPY api/go.mod api/go.sum /src/api/
COPY services/user/go.mod services/user/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY api/gen/ /src/api/gen/
COPY services/user/cmd/ ./cmd/
COPY services/user/internal/ ./internal/

# Static binary for distroless (see services/payment/Dockerfile for the flags).
# /out/keys is an empty folder for the final stage, see below.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/user ./cmd/user && \
    mkdir -p /out/keys

# ---- Final stage ----------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/user /user

# /keys holds the JWT signing key (JWT_PRIVATE_KEY_FILE). It must exist in the image,
# owned by nonroot: when an empty named volume is mounted there, Docker copies the
# folder's owner into it, so the keygen job (also nonroot) can write the key.
COPY --from=build --chown=nonroot:nonroot /out/keys /keys

USER nonroot:nonroot

# 8080: public HTTP (sign-up, login, /me, JWKS). 9090: internal connect/gRPC API (GetUser).
EXPOSE 8080 9090

# No HEALTHCHECK: distroless has no shell or curl. Kubernetes probes call GET /healthz.

ENTRYPOINT ["/user"]
