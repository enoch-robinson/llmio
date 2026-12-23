# syntax=docker/dockerfile:1.7

# Build stage for the frontend
# 前端产物与目标架构无关，固定跑在构建机原生平台，
# 避免在 arm64 目标下经由 QEMU 模拟重复构建一遍
FROM --platform=$BUILDPLATFORM node:22 AS frontend-build
WORKDIR /app
# pnpm-workspace.yaml 定义 ignoredBuiltDependencies，必须与 lockfile 一起拷贝，
# 否则 pnpm 会因未批准的构建脚本而中断安装
COPY webui/package.json webui/pnpm-lock.yaml webui/pnpm-workspace.yaml ./
RUN npm install -g "$(node -p 'require("./package.json").packageManager')"
RUN --mount=type=cache,target=/root/.local/share/pnpm/store pnpm install --frozen-lockfile
COPY webui/ .
RUN pnpm run build

# Build once on the native builder, shared by both server architectures.
FROM --platform=$BUILDPLATFORM golang:1.26.11 AS helper-build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/llmio-auth/ ./cmd/llmio-auth/
COPY scripts/build-auth-helpers.sh ./scripts/
RUN --mount=type=cache,target=/root/.cache/go-build \
    sh scripts/build-auth-helpers.sh /helpers

# Build stage for the backend
# 同样跑在原生平台：Go 可直接交叉编译出目标架构的二进制，
# 无需在 QEMU 模拟环境中执行
FROM --platform=$BUILDPLATFORM golang:1.26.11 AS backend-build
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOPROXY='https://goproxy.io|direct' go mod download
COPY . .
# Copy the built frontend from frontend build stage
COPY --from=frontend-build /app/dist ./webui/dist
# -tags nomsgpack：Gin 默认注册 msgpack 绑定，会拖进整个 ugorji/go/codec
# （约 3.1 MiB 代码、二进制大 5.5 MiB）。本仓 23 处绑定全是 ShouldBindJSON，
# 没有任何 msgpack 入口，去掉它不影响任何客户端。加回来只需删掉这个 tag。
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -tags nomsgpack -ldflags="-s -w -X github.com/atopos31/llmio/consts.Version=${VERSION}" -o llmio .

# Final stage
# 用 distroless/static 而不是 alpine：二进制是 CGO_ENABLED=0 的完全静态链接
# （时区走 time/tzdata，根证书走 x509roots/fallback），运行期不需要 shell、
# 包管理器或 libc。alpine 那一层 3.7 MiB 的 busybox+apk 全部用不上；
# static-debian12 只带 ca-certificates、tzdata 与 /etc/passwd，压缩后约 0.7 MiB。
#
# 钉索引 digest（而不是 tag）的理由和固定 alpine 小版本一致：tag 会漂移，
# 漂移之后"同一份源码构建出两个不同镜像"就无从解释。升级时改这一行。
#
# 保留 root 用户：docker-compose 的 `./db:/app/db` 卷由宿主属主写入，
# 换成 nonroot(65532) 会让既有部署因卷权限失败。要收紧权限请同时改卷属主。
FROM gcr.io/distroless/static-debian12@sha256:d75cdd72874d4790092fcb1b058493ecf6bb5bf2b2b897045b00ff01d91843f2

WORKDIR /app

# Copy the binary from backend build stage
COPY --from=backend-build /app/llmio .
COPY --from=helper-build /helpers ./helpers

EXPOSE 7070

# Command to run the application
CMD ["./llmio"]
