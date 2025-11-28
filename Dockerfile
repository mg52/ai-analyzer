# ────────────────
# 1) Build Stage
# ────────────────
FROM golang:1.25.4-alpine AS builder

WORKDIR /src

COPY go.mod ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /usr/local/bin/analyzer-service \
    ./


# ────────────────
# 2) Runtime Stage
# ────────────────
FROM ollama/ollama:latest

USER root

# install curl + busybox httpd
RUN apt-get update \
 && apt-get install -y --no-install-recommends curl busybox \
 && rm -rf /var/lib/apt/lists/*

RUN useradd -m -d /home/appuser appuser

# Copy binary + entrypoint
COPY --from=builder /usr/local/bin/analyzer-service /usr/local/bin/
COPY entrypoint.sh /usr/local/bin/entrypoint.sh

# Copy UI folder
COPY index.html /ui/index.html

RUN chmod +x /usr/local/bin/entrypoint.sh \
    && chown -R appuser /usr/local/bin/analyzer-service /usr/local/bin/entrypoint.sh /ui

# Ensure Ollama folder exists
RUN mkdir -p /home/appuser/.ollama/models \
 && chown -R appuser:appuser /home/appuser/.ollama

USER appuser
ENV HOME=/home/appuser

ENV OLLAMA_HOST=127.0.0.1 \
    OLLAMA_MODEL=gemma3:4b \
    OLLAMA_PORT=11434 \
    SERVICE_PORT=8080 \
    UI_PORT=8000 \
    OLLAMA_MODELS=/home/appuser/.ollama

EXPOSE 11434 8080 8000

HEALTHCHECK --interval=15s --timeout=5s --start-period=30s \
  CMD curl --silent --fail http://localhost:${SERVICE_PORT}/health || exit 1

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
