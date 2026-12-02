# 构建上下文是 backend/。依赖在构建时下载，本机打包和服务器上的构建器都一样；下载过的依赖留在 Docker 的构建缓存里。
ARG FFMPEG_IMAGE=mwader/static-ffmpeg:9.0.2-1
FROM ${FFMPEG_IMAGE} AS media

FROM golang:1.26-alpine AS build
# 服务器上的构建器可以传入国内的 Go 代理，不传时用官方代理。
ARG GOPROXY=https://proxy.golang.org,direct
WORKDIR /src
COPY . .
# 先 go mod tidy 补齐 go.mod 和 go.sum：加了新依赖、本机又没有 Go 时也能构建。
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go mod tidy && CGO_ENABLED=0 go build -mod=mod -trimpath -ldflags="-s -w" -o /out/app .

FROM alpine:3.22
# 构建器可覆盖系统包镜像源；保留已下载的包，超时后重试可以复用。
ARG APK_MIRROR=https://dl-cdn.alpinelinux.org/alpine
RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
    case "$APK_MIRROR" in https://*) ;; *) echo "APK_MIRROR 必须是 HTTPS 地址" >&2; exit 1 ;; esac \
 && printf '%s/v3.22/main\n%s/v3.22/community\n' "${APK_MIRROR%/}" "${APK_MIRROR%/}" > /etc/apk/repositories \
 && apk --cache-dir /var/cache/apk add ca-certificates curl python3 py3-pillow font-noto font-noto-cjk \
 && adduser -D -u 10001 app
# 视频导出只调用这两个静态程序，避免逐个下载 Alpine 的 FFmpeg 依赖。
COPY --from=media /ffmpeg /ffprobe /usr/local/bin/
RUN ffmpeg -nostdin -loglevel error -f lavfi -i color=size=32x32 -f lavfi -i anullsrc \
      -t 0.1 -c:v libx264 -threads 1 -c:a aac /tmp/vocab-check.mp4 \
 && ffprobe -v error -show_entries format=duration /tmp/vocab-check.mp4 \
 && rm /tmp/vocab-check.mp4
# 构建时下载离线预生成的中文音频包（GitHub Release Asset；国内服务器可在构建器设置 ZH_AUDIO_URL 换镜像/代理地址）。
ARG ZH_AUDIO_URL=https://github.com/Beane-Big/vibebooth-module-vocab/releases/download/zh-audio-v1/zh-audio.db
ARG ZH_AUDIO_SHA256=b63b205f57b4097e6fbc63d09031fb73d071f2313092ed7ce02dff4958894f21
RUN if [ -n "$ZH_AUDIO_URL" ]; then \
      case "$ZH_AUDIO_URL" in https://*|http://*) ;; *) echo "ZH_AUDIO_URL 必须是 HTTP(S) 地址" >&2; exit 1 ;; esac; \
      mkdir -p /usr/local/share/vocab; \
      curl -fSL --retry 3 --retry-delay 2 "$ZH_AUDIO_URL" -o /usr/local/share/vocab/zh-audio.db; \
      if [ -n "$ZH_AUDIO_SHA256" ]; then \
        echo "$ZH_AUDIO_SHA256  /usr/local/share/vocab/zh-audio.db" | sha256sum -c -; \
      fi; \
    fi
COPY video.py /usr/local/lib/vocab-video.py
# 数据目录挂载命名卷；先建好并交给 app 用户，卷第一次创建时会沿用这个属主。
RUN mkdir /data && chown app /data
USER app
COPY --from=build /out/app /usr/local/bin/app
EXPOSE 8000
ENTRYPOINT ["app"]
