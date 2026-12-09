# syntax=docker/dockerfile:1

# Stage 1: build the Vue SPA (platform-independent output, so always run natively)
# Base images are pinned by digest (Dependabot keeps them current), so a
# rebuilt tag can't change what an existing commit builds.
FROM --platform=$BUILDPLATFORM node:26-trixie-slim@sha256:0266f6c9d930c7e62881a56f737231ea23fc02b0e96703da0784a09032f71389 AS frontend
WORKDIR /build
COPY internal/web/package*.json ./
# No dependency needs an install script; skipping them keeps package code from
# running at install time.
RUN npm ci --ignore-scripts
COPY internal/web/ ./
RUN npm run build

# Stage 2: cross-compile the Go binary with the embedded SPA
FROM --platform=$BUILDPLATFORM golang:1.27-trixie@sha256:ca6998586c00a2d9337f4ba25f3548ca39a5973b3f15e3d8353ed46fbb330fa2 AS backend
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
