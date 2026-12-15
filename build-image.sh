#!/usr/bin/env bash
# 一条命令出可跑的镜像：编译 Linux 单二进制（内嵌前端）→ 用完整 Dockerfile 打包。
#
# 与 Dockerfile.local 那种「换二进制」的土办法不同，这条路会把 skills/ 和 start.sh
# 也一起打进镜像，改这两个目录后必须走这里。
#
# 用法：
#   ./build-image.sh                      # 默认 tag artex-local:dev
#   ./build-image.sh myrepo/artex:dev     # 自定义 tag
#   ARTEX_BUILD_PROXY=http://host.docker.internal:7890 ./build-image.sh   # 指定构建代理
#   ARTEX_BUILD_MIRROR=mirrors.tuna.tsinghua.edu.cn ./build-image.sh      # 指定 apt 镜像
#
# 为什么需要代理参数：apt 走 deb.debian.org，本机 docker daemon 的代理经常 502，
# 但宿主上的代理（Clash 等）转发是通的。脚本会自己探一个能用的。
set -euo pipefail
cd "$(cd "$(dirname "$0")" && pwd)"

TAG="${1:-artex-local:dev}"
ARCH="${ARTEX_ARCH:-amd64}"
PROXY="${ARTEX_BUILD_PROXY:-}"
MIRROR="${ARTEX_BUILD_MIRROR:-}"

# 没显式指定代理就探一下宿主常见端口：能取到 Debian Release 文件才算可用。
if [ -z "$PROXY" ]; then
  for port in 7890 7897 10809 1080; do
    if curl -fsS -o /dev/null -m 4 -x "http://127.0.0.1:${port}" \
         http://deb.debian.org/debian/dists/bookworm/Release; then
      PROXY="http://host.docker.internal:${port}"
      echo "==> 探测到可用代理：127.0.0.1:${port}"
      break
    fi
  done
fi

echo "==> 编译 linux/${ARCH} 二进制（-tags embedui，内嵌 server/webui/dist）"
if [ ! -d server/webui/dist ] || [ -z "$(ls -A server/webui/dist 2>/dev/null)" ]; then
  echo "!! server/webui/dist 为空：镜像里不会有前端页面。" >&2
  echo "   先跑 (cd web && npm run build:static) && cp -r web/out server/webui/dist" >&2
  exit 1
fi
CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" \
  go build -tags embedui -o "dist/${ARCH}/artex" ./cmd/artex
ls -l "dist/${ARCH}/artex"

echo "==> 构建镜像 ${TAG}"
build_args=(--build-arg "TARGETARCH=${ARCH}")
if [ -n "$PROXY" ]; then
  echo "    apt 代理：${PROXY}"
  build_args+=(
    --build-arg "APT_PROXY=${PROXY}"
    --build-arg "HTTP_PROXY=${PROXY}"
    --build-arg "HTTPS_PROXY=${PROXY}"
  )
fi
if [ -n "$MIRROR" ]; then
  echo "    apt 镜像：${MIRROR}"
  build_args+=(--build-arg "APT_MIRROR=${MIRROR}")
fi
docker build "${build_args[@]}" -t "${TAG}" .

echo
echo "==> 完成：${TAG}"
echo "    切换运行：.env 里 ARTEX_IMAGE/ARTEX_TAG 指到它，然后"
echo "    docker compose -f docker-compose.full.yml up -d"
