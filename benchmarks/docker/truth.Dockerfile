FROM python:3.12-slim
RUN pip install --no-cache-dir pglast==8.8 "psycopg[binary]==3.3.3" || pip install --no-cache-dir pglast==8.8 "psycopg[binary]"
