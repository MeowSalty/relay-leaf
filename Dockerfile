# 前端构建阶段
FROM --platform=$BUILDPLATFORM node:lts-alpine AS frontend-builder

RUN corepack enable && corepack prepare pnpm@10 --activate

WORKDIR /src/frontend

COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile

COPY frontend/ ./
COPY docs/public/llms-starlark.txt /src/docs/public/llms-starlark.txt
RUN pnpm run build

# 后端构建阶段（始终在原生 BUILDPLATFORM 上交叉编译，避免 QEMU 慢编译）
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS backend-builder

WORKDIR /src/backend

COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./
COPY --from=frontend-builder /src/frontend/dist ./internal/adminweb/dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
    go build -tags adminweb -trimpath \
    -ldflags="-s -w -X main.buildVersion=${VERSION} -X main.buildCommit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
    -o /relay-leaf ./cmd/relay-leaf

# 运行阶段
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -g '' appuser \
    && mkdir -p /app/data \
    && chown -R appuser:appuser /app

COPY --from=backend-builder /relay-leaf /usr/local/bin/relay-leaf

USER appuser
WORKDIR /app

ENV RELAY_LEAF_LISTEN=0.0.0.0:8080 \
    RELAY_LEAF_SQLITE_PATH=/app/data/relay-leaf.db \
    RELAY_LEAF_CATALOG_CACHE_DIR=/app/data/catalog

EXPOSE 8080
VOLUME ["/app/data"]

ENTRYPOINT ["relay-leaf"]
CMD ["serve"]
