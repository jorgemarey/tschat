# syntax=docker/dockerfile:1

# Cross-compile on the build platform instead of emulating the target one.
FROM --platform=$BUILDPLATFORM golang:1.27.4 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/tschat ./cmd/tschat
RUN mkdir /out/data

# Static base with CA certificates, /tmp and a non-root user (uid 65532).
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/tschat /usr/local/bin/tschat
# Working directory for the hub: databases, attachments and the server key
# (relative paths in a config resolve here). Volumes mounted here get its
# ownership, so the non-root user can write to them.
COPY --from=build --chown=65532:65532 /out/data /var/lib/tschat
WORKDIR /var/lib/tschat
ENTRYPOINT ["/usr/local/bin/tschat"]
# A stateless hub with one open room. Override with e.g.
#   serve -c /etc/tschat/tschat.hcl
CMD ["serve"]
