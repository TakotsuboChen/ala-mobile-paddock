# Stage 1: Build React 19 + Rsbuild + Tailwind CSS 4 SPA
FROM oven/bun:1-alpine AS frontend-builder
WORKDIR /build/web
COPY web/package.json web/bun.lock ./
RUN --mount=type=cache,id=paddock-bun-cache,target=/root/.bun/install/cache \
    bun install --frozen-lockfile
COPY web ./
COPY VERSION /build/VERSION
RUN bun run build

# Stage 2: Build Go 1.26 static binary with embedded SQL migrations and SPA assets
FROM golang:1.26-alpine AS backend-builder
ENV GO111MODULE=on CGO_ENABLED=0
ARG TARGETOS
ARG TARGETARCH
ENV GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64}

WORKDIR /build
COPY go.mod go.sum ./
RUN --mount=type=cache,id=paddock-go-mod,target=/go/pkg/mod \
    go mod download

COPY common ./common
COPY constant ./constant
COPY controller ./controller
COPY dto ./dto
COPY middleware ./middleware
COPY migrations ./migrations
COPY model ./model
COPY router ./router
COPY service ./service
COPY embeds.go main.go VERSION ./
COPY --from=frontend-builder /build/web/dist ./web/dist

RUN --mount=type=cache,id=paddock-go-mod,target=/go/pkg/mod \
    --mount=type=cache,id=paddock-go-build,target=/root/.cache/go-build \
    go build -trimpath \
      -ldflags="-s -w -X 'github.com/TakotsuboChen/ala-mobile-paddock/constant.Version=$(cat VERSION)'" \
      -o /out/paddock-api .

# Stage 3: Minimal production runtime
FROM alpine:latest
RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -H paddock
COPY --from=backend-builder /out/paddock-api /usr/local/bin/paddock-api
USER paddock
ENV BIND_ADDR=0.0.0.0:8080 \
    GIN_MODE=release
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/paddock-api"]
