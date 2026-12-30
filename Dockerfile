# 构建阶段
FROM golang:1.27.5-alpine3.24 AS source
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM source AS build
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/nbco ./cmd/nbco

# 运行阶段。中枢只运行 eino API 引擎；AI 员工请把 nbco-worker 装到真实工作机。
FROM alpine:3.24.4 AS hub
RUN apk add --no-cache ca-certificates tzdata poppler-utils \
    tesseract-ocr tesseract-ocr-data-chi_sim tesseract-ocr-data-eng
COPY --from=build /out/nbco /usr/local/bin/nbco
ENTRYPOINT ["nbco"]
CMD ["-config", "/etc/nbco/nbco.json"]

# Optional, selected by docker-compose.workers.yml.
FROM source AS worker-releases
RUN WORKER_RELEASE_DIR=/out/worker sh scripts/build-worker-releases.sh

FROM hub AS with-workers
COPY --from=worker-releases /out/worker /downloads/worker

# Isolated, native-platform Worker. No hub executable, database or CLI login.
FROM source AS worker-build
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/nbco-worker ./cmd/nbco-worker

FROM alpine:3.24.4 AS worker-sandbox
RUN apk add --no-cache ca-certificates tzdata git bash python3 \
    && addgroup -g 10001 worker && adduser -D -u 10001 -G worker worker \
    && mkdir -p /home/worker/.config/nbco /home/worker/nbco-work \
    && chown -R worker:worker /home/worker
COPY --from=worker-build /out/nbco-worker /usr/local/bin/nbco-worker
COPY --chmod=755 deploy/worker-sandbox/entrypoint.sh /usr/local/bin/nbco-worker-entrypoint
ENV HOME=/home/worker NBCO_ENGINE=builtin
USER worker
WORKDIR /home/worker
ENTRYPOINT ["/usr/local/bin/nbco-worker-entrypoint"]

FROM hub AS nbco
