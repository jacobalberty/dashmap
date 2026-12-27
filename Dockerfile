# syntax=docker/dockerfile:1

# Stage 1: build the Vue SPA (platform-independent output, so always run natively)
# Base images are pinned by digest (Dependabot keeps them current), so a
# rebuilt tag can't change what an existing commit builds.
FROM --platform=$BUILDPLATFORM node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS frontend
WORKDIR /build
COPY internal/web/package*.json ./
# No dependency needs an install script; skipping them keeps package code from
# running at install time.
RUN npm ci --ignore-scripts
COPY internal/web/ ./
RUN npm run build

# Stage 2: cross-compile the Go binary with the embedded SPA
FROM --platform=$BUILDPLATFORM golang:1.27-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS backend
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /build/dist ./internal/web/dist
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -buildvcs=false -tags embedspa \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /dashmap ./cmd/dashmap

# Stage 3: minimal distroless runtime (non-root)
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.title="dashmap" \
      org.opencontainers.image.description="Browse Tesla dashcam footage on a map and calendar" \
      org.opencontainers.image.source="https://github.com/jacobalberty/dashmap"
COPY --from=backend /dashmap /dashmap
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["/dashmap", "healthcheck"]
ENTRYPOINT ["/dashmap"]
CMD ["serve"]
