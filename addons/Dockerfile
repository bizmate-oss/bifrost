# Bifrost with the add-ons (scoped API keys, clustering). Build from the repository root:
#
#   docker build -f addons/Dockerfile --build-arg VERSION=2.4.0-addons -t <registry>/bifrost:2.4.0-addons .
#
# The runtime stage matches transports/Dockerfile, so the standard Helm chart runs it unchanged.

# --- UI: upstream ui/ with the add-on overlay and translations applied ---
FROM node:25-alpine3.23@sha256:bdf2cca6fe3dabd014ea60163eca3f0f7015fbd5c7ee1b0e9ccb4ced6eb02ef4 AS ui-builder
WORKDIR /app
RUN apk upgrade --no-cache
COPY ui/package*.json ./
RUN npm ci
COPY ui/ ./
COPY addons/ui/ /addons-ui/
RUN cp -R /addons-ui/overlay/. ./ && \
  node /addons-ui/mergeLocales.mjs /addons-ui/locales ./locales && \
  npx vite build

# --- Go: the add-on binary, built against the upstream modules in this checkout ---
FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
WORKDIR /src
RUN apk upgrade --no-cache && \
  apk add --no-cache gcc musl-dev sqlite-dev binutils binutils-gold
ENV CGO_ENABLED=1 GOOS=linux GOWORK=off
COPY core/ core/
COPY framework/ framework/
COPY plugins/ plugins/
COPY transports/ transports/
COPY addons/ addons/
WORKDIR /src/addons
RUN go mod download
RUN rm -rf cmd/bifrost-http/ui
COPY --from=ui-builder /app/out cmd/bifrost-http/ui
ARG VERSION=unknown
RUN go build \
  -ldflags="-w -s -X main.Version=v${VERSION} -extldflags '-static'" \
  -a -trimpath \
  -tags "sqlite_static" \
  -o /app/main \
  ./cmd/bifrost-http

# --- Runtime: same as transports/Dockerfile ---
FROM alpine:3.23.7@sha256:ff7f0c727dd796aa36787bfcd9a64bf35a6ce72a73451b3359fde849b6703d63
WORKDIR /app
RUN apk upgrade --no-cache && \
  apk add --no-cache musl libgcc ca-certificates zlib
COPY --from=builder /app/main .
COPY transports/docker-entrypoint.sh .

ARG ARG_APP_PORT=8080
ARG ARG_APP_HOST=0.0.0.0
ARG ARG_LOG_LEVEL=info
ARG ARG_LOG_STYLE=json
ARG ARG_APP_DIR=/app/data
ENV APP_PORT=$ARG_APP_PORT \
  APP_HOST=$ARG_APP_HOST \
  LOG_LEVEL=$ARG_LOG_LEVEL \
  LOG_STYLE=$ARG_LOG_STYLE \
  APP_DIR=$ARG_APP_DIR
ENV GOGC="" \
  GOMEMLIMIT=""

RUN mkdir -p "$APP_DIR/logs" && \
  adduser -D -s /bin/sh appuser && \
  chown -R appuser:appuser /app && \
  chown -R appuser:0 "$APP_DIR" && \
  { [ "$APP_DIR" = "/app" ] || chmod -R g=rwX "$APP_DIR"; } && \
  chmod +x /app/docker-entrypoint.sh
USER 1000:0

VOLUME ["${APP_DIR}"]
EXPOSE $APP_PORT
HEALTHCHECK --interval=30s --timeout=10s --start-period=5s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:${APP_PORT}/health || exit 1
ENTRYPOINT ["/app/docker-entrypoint.sh"]
CMD ["/app/main"]
