# Build stage: Go version matches the go directive in go.mod
FROM golang:1.27-alpine3.24 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
# Static binary without local paths or debug symbols
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/job-scraper ./cmd/scraper

# Runtime stage: pinned Alpine (ships ca-certificates-bundle and busybox wget
# for the health check; zoneinfo is embedded in the binary via time/tzdata)
FROM alpine:3.25.0

RUN addgroup -S -g 10001 app && adduser -S -D -H -u 10001 -G app app

ENV JOBSCRAPER_PROMPT_PATH=/app/prompts
ENV JOBSCRAPER_CONFIG_PATH=/app/configs

WORKDIR /app

# Owned by root and read-only for the app user
COPY --from=builder /out/job-scraper ./job-scraper
COPY configs/ ./configs/
COPY prompts/ ./prompts/

USER 10001:10001

HEALTHCHECK --interval=30s --timeout=3s --start-period=20s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/health || exit 1

# API
EXPOSE 8080
# Prometheus metrics
EXPOSE 2112

ENTRYPOINT ["/app/job-scraper"]
