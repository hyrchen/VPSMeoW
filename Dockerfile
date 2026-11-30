# 构建阶段：纯 Go（modernc.org/sqlite 无需 CGO），交叉编译到目标架构。
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
# VERSION 由 CD 按 Release 标签传入（如 1.0.0），用于启动通知和更新检查。
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X github.com/hyrchen/VPSMeoW/internal/app.Version=$VERSION" -o /out/vpsmeow ./cmd/vpsmeow \
 && mkdir -p /out/data

# 运行阶段：scratch + CA 证书 + 时区数据。
# 默认以 root 运行：宿主机目录挂载（-v /opt/vpsmeow:/data）属主多为 root，
# 非 root 用户无法写入。scratch 内只有一个静态二进制，攻击面很小；
# 需要非 root 时可加 --user 并自行调整目录属主。
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /usr/local/go/lib/time/zoneinfo.zip /zoneinfo.zip
COPY --from=build /out/data /data
COPY --from=build /out/vpsmeow /vpsmeow
ENV ZONEINFO=/zoneinfo.zip
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/vpsmeow"]
