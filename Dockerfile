# One Dockerfile for all services. Build from the repository root:
#
#   docker build --build-arg SERVICE=order -t micro-order .
#
# SERVICE is one of: order, inventory, notification.

# ---- build ------------------------------------------------------------------
FROM golang:1.27-alpine AS build
ARG SERVICE
RUN test -n "$SERVICE" || (echo "pass --build-arg SERVICE=<order|inventory|notification>" && false)

# Each service's go.mod replaces micro.local/pkg with ../../pkg, so building one service
# needs only that service and pkg. GOWORK=off keeps the other workspace modules out.
ENV GOWORK=off CGO_ENABLED=0 GOFLAGS=-trimpath

WORKDIR /src
COPY pkg/go.mod pkg/go.sum ./pkg/
COPY services/${SERVICE}/go.mod services/${SERVICE}/go.sum ./services/${SERVICE}/

# Dependencies change rarely: download them in their own cached layer.
WORKDIR /src/services/${SERVICE}
RUN --mount=type=cache,target=/go/pkg/mod go mod download

WORKDIR /src
COPY pkg ./pkg
COPY services/${SERVICE} ./services/${SERVICE}

WORKDIR /src/services/${SERVICE}
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -ldflags="-s -w" -o /out/service ./cmd/${SERVICE}

# ---- run --------------------------------------------------------------------
# distroless/static: no shell, no package manager, runs as a non-root user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/service /service

USER nonroot:nonroot
ENTRYPOINT ["/service"]
