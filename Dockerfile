FROM golang:1.27-alpine AS builder

WORKDIR /build

COPY . .

ARG VERSION=dev

RUN go build -trimpath -ldflags="-s -w -X 'telegram-ollama-reply-bot/internal/buildinfo.Version=${VERSION}'" -o /tmp/app ./cmd/bot


FROM alpine:3.25

WORKDIR /app

COPY --from=builder /tmp/app .

# The bot runs as a fixed non-root uid/gid (10001) and owns /data, so a fresh
# named volume mounted there inherits that ownership.
RUN addgroup -S -g 10001 app \
    && adduser -S -D -H -u 10001 -G app app \
    && mkdir -p /data \
    && chown 10001:10001 /data

VOLUME ["/data"]

USER 10001:10001

ENV LLM__BACKENDS__OPENAI_COMPAT__BASE_URL="" \
    LLM__BACKENDS__OPENAI_COMPAT__API_TOKEN="" \
    BOT__TELEGRAM__TOKEN="" \
    PERSISTENT__STORE_PATH="/data/db.sqlite"

ENTRYPOINT ["/app/app"]
CMD ["bot"]
