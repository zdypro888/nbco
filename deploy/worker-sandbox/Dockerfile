# Optional CLI image for a standalone worker host with access to hub downloads.
# docker build --build-arg SERVER=https://nbco.example.com -t nbco-worker .
FROM node:24.24.0-trixie-slim AS cli

ARG NPM_VERSION=12.2.3
ARG CODEX_VERSION=0.180.0
ARG CLAUDE_CODE_VERSION=2.1.358

RUN apt-get update && apt-get install -y --no-install-recommends \
    git curl ca-certificates build-essential python3 \
    && rm -rf /var/lib/apt/lists/*

RUN npm install -g "npm@${NPM_VERSION}" \
    && npm install -g --allow-scripts=@anthropic-ai/claude-code \
       "@openai/codex@${CODEX_VERSION}" "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
    && codex --version && claude --version \
    && npm cache clean --force

ARG SERVER
ARG TARGETARCH
ARG WORKER_BIN
RUN set -eu; \
    : "${SERVER:?pass the hub URL as SERVER}"; \
    file="${WORKER_BIN:-nbco-worker-linux-${TARGETARCH}}"; \
    base="${SERVER%/}/downloads/worker/$file"; \
    curl -fsSL -o /tmp/worker.sha256 "$base.sha256"; \
    curl -fsSL -o /usr/local/bin/nbco-worker "$base"; \
    digest="$(awk 'NR == 1 {print $1}' /tmp/worker.sha256)"; \
    test "${#digest}" -eq 64; \
    printf '%s  /usr/local/bin/nbco-worker\n' "$digest" | sha256sum -c -; \
    rm /tmp/worker.sha256; \
    chmod 755 /usr/local/bin/nbco-worker

RUN useradd -m -u 10001 worker \
    && mkdir -p /home/worker/.config/nbco /home/worker/nbco-work \
    && chown -R worker:worker /home/worker
COPY --chmod=755 entrypoint.sh /usr/local/bin/nbco-worker-entrypoint
ENV HOME=/home/worker
USER worker
WORKDIR /home/worker
ENTRYPOINT ["/usr/local/bin/nbco-worker-entrypoint"]
