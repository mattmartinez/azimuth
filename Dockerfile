# syntax=docker/dockerfile:1

FROM docker.io/library/python:3.12-slim AS collector

RUN pip install --no-cache-dir pyyaml==6.0.2 \
    && useradd -u 1000 -m -s /usr/sbin/nologin azimuth \
    && mkdir -p /state /api \
    && chown 1000:1000 /state /api

WORKDIR /app
COPY azimuth /app/azimuth
RUN chmod -R a+rX /app/azimuth

USER 1000:1000
ENTRYPOINT ["python3", "-m", "azimuth.collector"]


FROM docker.io/nginxinc/nginx-unprivileged:1.27-alpine AS web

COPY --chown=101:101 nginx/default.conf /etc/nginx/conf.d/default.conf
COPY --chown=101:101 web /data/web

EXPOSE 8080
