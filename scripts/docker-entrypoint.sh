#!/bin/sh
set -eu

# Ensure minimal default config exists in /data so first-time users can open
# 8099 Setup Wizard immediately without touching the CLI.
if [ ! -f "${CONFIG_PATH:-/data/config.json}" ]; then
  printf '{"version":1,"managed_groups":[]}\n' > "${CONFIG_PATH:-/data/config.json}"
fi

# Generate a random internal Control API token if none provided.
if [ -z "${CONTROL_API_TOKEN:-}" ]; then
  TOKEN_FILE="/data/.control-api-token"
  if [ ! -f "$TOKEN_FILE" ]; then
    head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$TOKEN_FILE"
    chmod 600 "$TOKEN_FILE"
  fi
  CONTROL_API_TOKEN="$(cat "$TOKEN_FILE")"
  export CONTROL_API_TOKEN
fi

# Start 8099 Dashboard BFF in background and Go bot in foreground (auto-restart
# loop so wizard credential reload works cleanly inside a single container).
(cd /app/dashboard && exec node server/index.js) &
DASH_PID=$!

trap 'kill "$DASH_PID" 2>/dev/null || true; exit 0' INT TERM

while true; do
  if [ -n "${BOT_TOKEN:-}" ] || [ -f "/data/bot-setup-credentials.env" ]; then
    /app/tg-bot || true
    sleep 2
  else
    sleep 3
  fi
done
