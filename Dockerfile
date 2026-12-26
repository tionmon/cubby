# Stage 1: Build Svelte 5 frontend + pre-compress (.br/.gz) + enforce size budgets
FROM node:22-alpine AS web
WORKDIR /src/web
RUN corepack enable && corepack prepare pnpm@10.14.0 --activate
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

# Stage 2: Build static Go binary (CGO_ENABLED=0)
FROM golang:1.26-alpine AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=web /src/internal/webassets/dist ./internal/webassets/dist
ARG VERSION=0.1.0
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/cubby ./cmd/cubby

# Stage 3: Minimal scratch image with CA certs for S3/OIDC/WebDAV TLS
FROM scratch
COPY --from=backend /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=backend /out/cubby /cubby
VOLUME ["/data"]
EXPOSE 8080 53317/tcp 53317/udp
ENTRYPOINT ["/cubby", "serve", "--data-dir", "/data"]
