# 构建上下文是 backend/。依赖在构建时下载，本机打包和服务器上的构建器都一样；下载过的依赖留在 Docker 的构建缓存里。
FROM golang:1.26-alpine AS build
# 服务器上的构建器可以传入国内的 Go 代理，不传时用官方代理。
ARG GOPROXY=https://proxy.golang.org,direct
WORKDIR /src
COPY . .
# 先 go mod tidy 补齐 go.mod 和 go.sum：加了新依赖、本机又没有 Go 时也能构建。
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go mod tidy \
 && CGO_ENABLED=0 go build -mod=mod -trimpath -ldflags="-s -w" -o /out/app . \
 && CGO_ENABLED=0 go build -mod=mod -trimpath -ldflags="-s -w" -o /out/fetch ./cmd/fetch
# 在 build 阶段（golang:1.26-alpine 自带根证书）拉取离线中文音频包，并用 BuildKit 缓存挂载支持 HTTP Range 断点续传：
# 即使首次网络慢被构建器超时中止，重试时也会从已下载字节继续，且后续改业务代码命中 SHA256 直接秒过。
ARG ZH_AUDIO_URL=https://github.com/Beane-Big/vibebooth-module-vocab/releases/download/zh-audio-v2/zh-audio.db
ARG ZH_AUDIO_SHA256=f91d59a47beded2dc5fc900d15bdb54d9835916a38e57f9726349a1c10bc254f
RUN --mount=type=cache,target=/cache/vocab,sharing=locked \
    mkdir -p /out/vocab \
 && if [ -n "$ZH_AUDIO_URL" ]; then \
      /out/fetch -cache "/cache/vocab/zh-audio-${ZH_AUDIO_SHA256}.part" -sha256 "$ZH_AUDIO_SHA256" -out /out/vocab/zh-audio.db "$ZH_AUDIO_URL"; \
    fi

FROM alpine:3.22
# 构建器可覆盖系统包镜像源；指令与旧版本保持逐字一致，直接复用服务器上已有的 143 个系统包镜像层缓存。
ARG APK_MIRROR=https://dl-cdn.alpinelinux.org/alpine
RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
    case "$APK_MIRROR" in https://*) ;; *) echo "APK_MIRROR 必须是 HTTPS 地址" >&2; exit 1 ;; esac \
 && printf '%s/v3.22/main\n%s/v3.22/community\n' "${APK_MIRROR%/}" "${APK_MIRROR%/}" > /etc/apk/repositories \
 && apk --cache-dir /var/cache/apk add ffmpeg python3 py3-pillow font-noto font-noto-cjk \
 && adduser -D -u 10001 app
COPY video.py /usr/local/lib/vocab-video.py
# 数据目录挂载命名卷；先建好并交给 app 用户，卷第一次创建时会沿用这个属主。
RUN mkdir /data && chown app /data
USER app
COPY --from=build /out/vocab /usr/local/share/vocab
COPY --from=build /out/app /usr/local/bin/app
EXPOSE 8000
ENTRYPOINT ["app"]
