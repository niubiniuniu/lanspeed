# lanspeed 局域网测速

在 Alpine 等 Linux 或 Windows 上运行一个程序，局域网里的手机、电脑用浏览器打开就能测到服务器的下载、上传和延迟。
只用 Go 标准库，网页内嵌在程序里，静态编译，不依赖 glibc。

## 编译

推送到 GitHub 后 Actions 会自动编译 Linux 和 Windows 的 amd64、arm64，在 Actions 页面下载产物。
打标签会同时发布到 Release：

```sh
git tag v1.0.0 && git push origin v1.0.0
```

自己编译：`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o lanspeed .`

## 在 Alpine 上运行

x64 用 `lanspeed-linux-amd64`，树莓派等 ARM 设备用 `lanspeed-linux-arm64`。普通用户即可运行：

```sh
chmod +x lanspeed-linux-amd64
./lanspeed-linux-amd64 start
```

启动后会打印访问地址，如 `http://192.168.1.2:8686`。关掉终端也会继续运行。

| 命令 | 作用 |
|---|---|
| `start` | 后台启动，可以带参数：`start -addr :9000` |
| `stop` | 停止 |
| `restart` | 重启，不另给参数就沿用上次的 |
| `status` | 查看是否在运行 |
| 不带命令 | 在前台运行，按 Ctrl+C 停止 |

程序所在目录会生成 `data`（测速记录）、`<程序名>.log`（日志）和 `<程序名>.pid`（运行状态），所以该目录要能写入。

## 在 Windows 上运行

普通电脑用 `lanspeed-windows-amd64.exe`，ARM 电脑用 `lanspeed-windows-arm64.exe`。命令和参数与 Linux 完全一样，在程序所在目录打开终端：

```powershell
.\lanspeed-windows-amd64.exe start
.\lanspeed-windows-amd64.exe start -addr :9000 -data D:\lanspeed
.\lanspeed-windows-amd64.exe stop
```

直接双击则在前台运行，关掉窗口就停止。
第一次启动时 Windows 防火墙会询问，要允许“专用网络”，否则其他设备打不开。
升级前先 `stop`，程序运行时文件无法替换。

## 用 Podman 容器运行

推送到 GitHub 后 Actions 会把 amd64 和 arm64 镜像推到 `ghcr.io/用户名/仓库名`。

先用 root 建好数据目录，交给运行容器的普通用户（这里以 `alpine` 为例）：

```sh
mkdir -p /mnt/lanspeed && chown alpine /mnt/lanspeed
```

再切换到这个用户，把 `compose.yaml` 里的镜像地址改成自己的，在它所在的目录执行：

```sh
podman-compose up -d
podman logs lanspeed        # 查看访问地址
```

升级：`podman-compose pull && podman-compose down && podman-compose up -d`

不用 compose 的话：

```sh
podman run -d --name lanspeed --network host --restart unless-stopped \
  --read-only --cap-drop ALL --security-opt no-new-privileges \
  -v /mnt/lanspeed:/data ghcr.io/用户名/lanspeed:latest
```

- 仓库是私有的，镜像也是私有的：先 `podman login ghcr.io`（密码填有 `read:packages` 权限的令牌），或在 GitHub 的 Packages 页面把镜像设为公开。
- 不想用 ghcr.io，可以在源码目录自己构建：`podman build -t lanspeed .`，然后把镜像地址写成 `localhost/lanspeed`。
- 从二进制方式换过来：先 `stop`，再把原来 `data` 里的 `results.json` 复制到 `/mnt/lanspeed`。

## 用 Caddy 反代

HTTPS 网站默认使用 HTTP/2 和 HTTP/3，浏览器会把多条测速连接并成一条，延迟稍高就跑不快。给测速域名单独改成 HTTP/1.1 即可，其他网站不受影响：

```
speed.example.com {
	tls {
		alpn http/1.1
	}
	header Alt-Svc clear
	reverse_proxy 127.0.0.1:8686
}
```

用自己的证书时，写成 `tls /路径/证书.pem /路径/私钥.pem {`，里面照旧。
`Alt-Svc clear` 让浏览器忘掉之前记住的 HTTP/3 地址。

## 参数

| 参数 | 默认 | 说明 |
|---|---|---|
| `-addr` | `:8686` | 监听地址 |
| `-data` | 程序所在目录的 `data` | 记录保存目录，最多保留 500 条 |
| `-allow-public` | 关 | 允许公网地址访问 |
| `-v` | | 显示版本 |

## 注意

- 测局域网请直接打开 IP 和端口，不要经过反代。
- 经过同机的 Caddy 反代时，会从 `X-Forwarded-For` 识别访问者。公网地址默认被拒绝，要放行得加 `-allow-public`。
- 公网访问者只显示地区（国内到市，国外到国家），公网 IP 不保存，也不会出现在测速记录里；“本机”一栏的 IP 只有访问者自己能看到。外网访问者也看不到记录里的内网 IP。
- 没有登录功能，局域网内的人都能测速、查看和删除记录。默认拒绝公网地址，请不要做端口转发。
- 上传速度按服务器实际收到的字节数计算；平均值不含开头的提速阶段。
- 千兆网口的实际上限约 940 Mbps，差的部分是以太网和 TCP 的协议开销。
- 2.5G 以上时，浏览器和 CPU 可能先成为瓶颈，测出来的是下限。

## 归属地数据

`geo/geo.bin.gz` 由 [ip2region](https://github.com/lionsoul2014/ip2region)（Apache-2.0 / MIT）的数据精简而来，查询在本机完成，不调用外部接口。
想更新时，下载它 `data` 目录里的 `ipv4_source.txt` 和 `ipv6_source.txt`，然后执行：

```sh
go run ./tools/geogen ipv4_source.txt ipv6_source.txt
```
