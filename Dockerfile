# Stage 1: Build embedded React + D3 UI
FROM node:22-alpine AS ui-builder
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# Stage 2: Build static Go binary
FROM golang:1.26-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=ui-builder /src/internal/ui/dist ./internal/ui/dist
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/tessera ./cmd/tessera

# Stage 3: Minimal runtime image
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 tessera
WORKDIR /data
COPY --from=go-builder /out/tessera /usr/local/bin/tessera
USER tessera
EXPOSE 9440 4317
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:9440/healthz || exit 1
ENTRYPOINT ["tessera"]
CMD ["serve", "--addr", ":9440", "--otlp-grpc", ":4317", "--db", "sqlite:///data/tessera.db"]
