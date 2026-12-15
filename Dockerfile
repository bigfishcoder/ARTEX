# syntax=docker/dockerfile:1
#
# 运行镜像（不在镜像里编译）：只装常用工具，放入**预编译好的 Linux 单二进制**。
# 二进制由 CI 的 binaries job 交叉编译（纯 Go、无 QEMU），按目标架构放在
# 构建上下文的 dist/<TARGETARCH>/artex。这样多架构构建时 arm64 只需模拟 apt 层，
# 不再模拟 Next/Go 编译，速度快得多。
#
# 本地手动构建镜像时，先自行准备二进制：
#   cd web && npm run build:static && cd ..
#   cp -r web/out server/webui/dist
#   CGO_ENABLED=0 GOARCH=amd64 go build -tags embedui -o dist/amd64/artex ./cmd/artex
#   docker build -t artex:local .
FROM debian:bookworm-slim
ARG TARGETARCH
# 主服务镜像只保留运行 ARTEX Go 控制面所需的最小基础依赖；
# 渗透工具链与 Playwright/Chromium 已拆入独立沙箱镜像（Dockerfile.sandbox）。
#
# 构建期网络（可选，默认不启用，上游 CI 行为不变）：
#   APT_PROXY   apt 走的 HTTP 代理，例如 http://host.docker.internal:7890
#   APT_MIRROR  替换 deb.debian.org 的镜像域名，例如 mirrors.tuna.tsinghua.edu.cn
# 国内/代理不稳时用 ./build-image.sh，它会自动探测并带上这两个参数。
ARG APT_PROXY=""
ARG APT_MIRROR=""
RUN set -eux; \
    if [ -n "$APT_MIRROR" ]; then \
      sed -i "s|http://deb.debian.org|http://${APT_MIRROR}|g" /etc/apt/sources.list.d/debian.sources; \
    fi; \
    http_proxy="${APT_PROXY}" https_proxy="${APT_PROXY}" \
      apt-get -o Acquire::Retries=5 -o Acquire::http::Timeout=30 update; \
    http_proxy="${APT_PROXY}" https_proxy="${APT_PROXY}" \
      apt-get -o Acquire::Retries=5 -o Acquire::http::Timeout=30 install -y --no-install-recommends \
        ca-certificates curl tzdata; \
    rm -rf /var/lib/apt/lists/*
WORKDIR /app
ENV TZ=Asia/Shanghai
# 预编译好的对应架构二进制（dist/amd64/artex 或 dist/arm64/artex）
COPY dist/${TARGETARCH}/artex /app/artex
# 守护启动脚本：进程退出后按退出码决定是否重新拉起，页面一键更新靠它完成换装。
# 它同时负责把 SIGTERM 转发给 artex —— docker stop 只把信号发给 PID 1，
# 不转发的话 artex 收不到、做不了优雅关闭，10 秒后被 SIGKILL 硬杀。
COPY start.sh /app/start.sh
RUN chmod +x /app/artex /app/start.sh
COPY skills/ /app/skills/
# data/（SQLite + jwt.key）持久化点
VOLUME ["/app/data"]
EXPOSE 8787 8788
ENTRYPOINT ["/app/start.sh"]
CMD ["-addr", ":8787", "-proxy", ":8788"]
