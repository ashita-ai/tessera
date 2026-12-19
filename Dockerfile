# BuildKit skips the source stages when assembling a tested release binary.
FROM node:22-alpine AS ui-builder
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

FROM golang:1.26-alpine AS go-builder
ARG VERSION=2.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=ui-builder /src/internal/ui/dist ./internal/ui/dist
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false \
    -ldflags="-s -w -X github.com/ashita-ai/tessera/internal/config.Version=${VERSION}" \
    -o /out/tessera ./cmd/tessera

FROM alpine:3.23 AS runtime
RUN apk add --no-cache ca-certificates tzdata git \
    && git config --system safe.directory '*' \
    && adduser -D -u 10001 tessera \
    && mkdir -p /data && chown tessera:tessera /data
WORKDIR /data
USER tessera
EXPOSE 9440 4317
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:9440/healthz || exit 1
ENTRYPOINT ["tessera"]
CMD ["serve"]

FROM runtime AS packaged
ARG TARGETARCH
COPY --chmod=755 bin/release/tessera-linux-${TARGETARCH} /usr/local/bin/tessera

FROM runtime AS source
COPY --from=go-builder /out/tessera /usr/local/bin/tessera
