# ---- 前端 ----
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---- 后端 ----
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/wangzhipen/Dapeng-Agent/internal/app.Version=${VERSION}" -o /out/dapeng-agent ./cmd/dapeng-agent

# ---- 运行 ----
FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata poppler-utils && adduser -D -u 10001 app
WORKDIR /app
COPY --from=build /out/dapeng-agent /usr/local/bin/dapeng-agent
COPY agents.yaml connectors.yaml ./
COPY prompts ./prompts
COPY workflows ./workflows
COPY knowledge ./knowledge
COPY evals ./evals
RUN mkdir -p /app/data && chown app /app/data
USER app
ENV ADDR=0.0.0.0:8080 CONFIG_DIR=/app DATA_DIR=/app/data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:8080/readyz || exit 1
ENTRYPOINT ["dapeng-agent"]
CMD ["serve"]
