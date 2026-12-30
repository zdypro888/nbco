# Disposable runtime. Only the broker on the host can make web requests.
FROM node:24-trixie-slim@sha256:fc3d17e5f2086c620cceb5410af6a7b1e44e6e3079865fbd991101784c896fe6
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/chromium HOME=/work LANG=C.UTF-8 \
    PYTHONDONTWRITEBYTECODE=1 PIP_DISABLE_PIP_VERSION_CHECK=1
WORKDIR /opt/toolbox
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates python3 python3-venv fonts-noto-cjk \
    && npm install --ignore-scripts --no-fund --no-audit --no-package-lock playwright-core@1.66.1 \
    && node_modules/.bin/playwright-core install --with-deps --only-shell chromium \
    && python3 -m venv /opt/python \
    && /opt/python/bin/python -m pip download --no-cache-dir --only-binary=:all: -d /opt/wheels \
       openpyxl==3.1.5 xlsxwriter==3.2.9 pypdf==6.10.0 python-docx==1.2.0 pillow==12.2.0 beautifulsoup4==4.14.3 \
    && rm -rf /var/lib/apt/lists/* /root/.npm /work/.npm \
    && mkdir -p /work && chown 10001:10001 /work
COPY --chmod=0444 *.mjs ./
USER 10001:10001
WORKDIR /work
ENTRYPOINT ["node", "/opt/toolbox/run.mjs"]
