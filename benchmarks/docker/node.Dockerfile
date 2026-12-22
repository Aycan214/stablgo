FROM node:22-slim
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates && rm -rf /var/lib/apt/lists/*
RUN npm i -g squawk-cli@2.75.0 @flvmnt/pgfence@0.9.0 migrationpilot@1.6.4 locklint@1.0.2
RUN cd /opt && git clone -q --depth 1 --branch v1.0.0 https://github.com/alexandrmotologa/pg-lockguard && cd pg-lockguard && npm i -q --no-audit --no-fund && (npm run -s build || true) && npm i -g . \
 && cd /opt && git clone -q https://github.com/wonderful-guy/migration-guard && cd migration-guard && git checkout -q a39ab3d79b6d24c538295c2405a6f1f2ce2b5ddc && npm i -q --no-audit --no-fund && (npm run -s build || true) && npm i -g .
