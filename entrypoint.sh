#!/bin/sh
set -eu

# 1) Start Ollama's server in background
echo "[entrypoint] Starting Ollama server…"
ollama serve &

# 2) Wait for Ollama to be ready (up to 5 minutes, checking every 10 seconds)
echo "[entrypoint] Waiting for Ollama to be ready (timeout: 5 minutes)…"
max_attempts=30
attempt=1
until ollama list >/dev/null 2>&1; do
  if [ $attempt -ge $max_attempts ]; then
    echo "[entrypoint] ERROR: Ollama did not become ready after 5 minutes."
    exit 1
  fi
  echo "[entrypoint] Ollama not ready yet (attempt $attempt/$max_attempts), retrying in 10s…"
  attempt=$((attempt + 1))
  sleep 10
done
echo "[entrypoint] Ollama is ready."

# 3) Pull/update the model (only if not present)
echo "[entrypoint] Ensuring model '${OLLAMA_MODEL}' is available…"
if ollama show "${OLLAMA_MODEL}" >/dev/null 2>&1; then
  echo "[entrypoint] Model '${OLLAMA_MODEL}' already exists locally."
else
  echo "[entrypoint] Model '${OLLAMA_MODEL}' not found, pulling…"
  ollama pull "${OLLAMA_MODEL}"
  echo "[entrypoint] Model '${OLLAMA_MODEL}' successfully pulled."
fi

# 4) Start BusyBox web server
busybox httpd -f -p "$UI_PORT" -h /ui &

# 5) Launch the Go service
echo "[entrypoint] Starting analyzer-service on port ${SERVICE_PORT}…"
exec analyzer-service

