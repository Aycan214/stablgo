FROM python:3.12-slim
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates curl && rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir pgrubic==4.2.0
RUN python -m venv /opt/sml && /opt/sml/bin/pip install --no-cache-dir safemigrate-lint==1.4.0 && ln -sf /opt/sml/bin/safemigrate-lint /usr/local/bin/safemigrate-lint
RUN pip install --no-cache-dir git+https://github.com/duke5am/postgres-migration-safety-lint@55e13515b2fff55f929b9be4c86468bad90a7dbe
RUN curl -sSfL -o /usr/local/bin/eugene https://github.com/kaaveland/eugene/releases/download/0.8.5/eugene-x86_64-unknown-linux-musl && chmod +x /usr/local/bin/eugene \
 && curl -sSfL https://github.com/robert-sjoblom/pg-migration-lint/releases/download/v3.0.0/pg-migration-lint-3.0.0-x86_64-unknown-linux-musl.tar.gz | tar -xz -C /tmp && find /tmp -name 'pg-migration-lint' -type f -exec install {} /usr/local/bin/ \; \
 && curl -sSfL -o /usr/local/bin/squawk https://github.com/sbdchd/squawk/releases/download/v2.75.0/squawk-linux-musl-x64 && chmod +x /usr/local/bin/squawk
