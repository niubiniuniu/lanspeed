# 在编译机的架构上交叉编译，生成 arm64 镜像不需要模拟器
FROM --platform=$BUILDPLATFORM docker.io/library/golang:alpine AS build
ARG TARGETARCH VERSION=dev
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /lanspeed .

# 镜像里只有这一个程序
FROM scratch
COPY --from=build /lanspeed /lanspeed
EXPOSE 8686
VOLUME /data
ENTRYPOINT ["/lanspeed", "-data", "/data"]
