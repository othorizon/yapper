# syntax=docker/dockerfile:1

FROM node:22-slim AS web-builder
WORKDIR /src/web
RUN corepack enable && corepack prepare pnpm@10.22.0 --activate
COPY web/package.json web/pnpm-workspace.yaml web/pnpm-lock.yaml* web/tsconfig.base.json ./
COPY web/packages ./packages
COPY web/apps/admin ./apps/admin
RUN pnpm --filter @blurt/admin install --no-frozen-lockfile && pnpm --filter @blurt/admin build

FROM golang:1.24-bookworm AS go-builder
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src/server
COPY server/go.mod server/go.sum* ./
RUN go mod download
COPY server/ ./
COPY --from=web-builder /src/web/apps/admin/dist ./internal/webui/dist
# the source this image is built from, shown by GET /healthz ("commit", "built_at"): the build context has no .git,
# so pass them in — docker build --build-arg GIT_COMMIT=$(git rev-parse HEAD) --build-arg BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
ARG GIT_COMMIT=unknown
ARG BUILD_TIME=
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X github.com/blurt/team-server/internal/buildinfo.Commit=${GIT_COMMIT} -X github.com/blurt/team-server/internal/buildinfo.BuildTime=${BUILD_TIME}" \
      -o /out/blurt-server ./cmd/blurt-server

FROM debian:bookworm-slim
ARG GIT_COMMIT=unknown
LABEL org.opencontainers.image.revision=${GIT_COMMIT}
COPY --from=go-builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=go-builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=go-builder /out/blurt-server /usr/local/bin/blurt-server
COPY LICENSE NOTICE /usr/share/doc/yapper/
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/blurt-server"]
