# syntax=docker/dockerfile:1

FROM golang:1.22-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ums-schedule-api ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates wget \
    && addgroup -S app && adduser -S app -G app \
    && mkdir -p /data && chown -R app:app /data

WORKDIR /app
COPY --from=builder /out/ums-schedule-api /app/ums-schedule-api

ENV PORT=8080 \
    DB_PATH=/data/schedule.db \
    DEFAULT_TIMEZONE=Africa/Cairo \
    RETENTION_DAYS=7 \
    TRUST_PROXY=true

EXPOSE 8080
VOLUME ["/data"]

USER app

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget --no-verbose --tries=1 --spider http://127.0.0.1:${PORT}/healthz || exit 1

ENTRYPOINT ["/app/ums-schedule-api"]
