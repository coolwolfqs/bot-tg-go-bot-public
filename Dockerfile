# Multi-stage official container image (M1 / R181+C48)
FROM golang:1.23-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
COPY third_party ./third_party
COPY VERSION ./VERSION
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags "-s -w -X main.buildVersion=$(cat VERSION)" \
    -o /out/tg-bot ./cmd/bot

FROM node:22-alpine AS ui-builder
WORKDIR /ui
COPY dashboard/package*.json ./
RUN npm ci --no-audit --no-fund || npm install --no-audit --no-fund
COPY dashboard ./
RUN npm run build

FROM node:22-alpine
RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -S tgbot && adduser -S -G tgbot tgbot && \
    mkdir -p /app/dashboard /data && chown -R tgbot:tgbot /app /data
WORKDIR /app
COPY --from=go-builder /out/tg-bot /app/tg-bot
COPY --from=ui-builder /ui/dist /app/dashboard/dist
COPY --from=ui-builder /ui/server /app/dashboard/server
COPY --from=ui-builder /ui/package.json /app/dashboard/package.json
COPY --from=ui-builder /ui/VERSION /app/dashboard/VERSION
COPY --from=ui-builder /ui/node_modules /app/dashboard/node_modules
COPY scripts/docker-entrypoint.sh /app/docker-entrypoint.sh
RUN chmod 755 /app/tg-bot /app/docker-entrypoint.sh && chown -R tgbot:tgbot /app

USER tgbot
ENV CONFIG_PATH=/data/config.json \
    BOT_DATA_DIR=/data \
    PORT=8099 \
    NODE_ENV=production \
    CONTROL_API_ADDR=127.0.0.1:18081 \
    BOT_CONTROL_URL=http://127.0.0.1:18081/control/v1
EXPOSE 8099
VOLUME ["/data"]
ENTRYPOINT ["/app/docker-entrypoint.sh"]
