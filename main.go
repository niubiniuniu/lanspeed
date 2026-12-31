// lanspeed：局域网测速服务端。单文件运行，网页内嵌在程序里。
package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

// 编译时由 -ldflags "-X main.version=..." 写入
var version = "dev"

func init() {
	// Windows 从注册表读文件类型，有些电脑会把 .js 认成纯文本，浏览器就不执行了
	for ext, t := range map[string]string{
		".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
		".css": "text/css; charset=utf-8", ".svg": "image/svg+xml",
	} {
		mime.AddExtensionType(ext, t)
	}
}

func main() {
	exe, err := exePath()
	if err != nil {
		log.Fatal(err)
	}
	addr := flag.String("addr", ":8686", "监听地址，例如 :8686 或 192.168.1.2:8686")
	dataDir := flag.String("data", filepath.Join(filepath.Dir(exe), "data"), "测速记录的保存目录")
	allowPublic := flag.Bool("allow-public", false, "允许公网地址访问（默认只允许局域网）")
	showVersion := flag.Bool("v", false, "显示版本号")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, `用法：lanspeed [命令] [参数]

不带命令时在前台运行。命令：
  start    后台启动
  stop     停止后台运行
  restart  重启，不另给参数就沿用上次的
  status   查看是否在后台运行

参数：
`)
		flag.PrintDefaults()
	}
	flag.Parse()
	cmd := flag.Arg(0)
	if cmd != "" { // 命令后面还可以跟参数
		flag.CommandLine.Parse(flag.Args()[1:])
		if flag.NArg() > 0 {
			fmt.Fprintf(os.Stderr, "多余的参数：%s\n", flag.Arg(0))
			os.Exit(2)
		}
	}

	if *showVersion {
		fmt.Println("lanspeed", version)
		return
	}
	if *dataDir, err = filepath.Abs(*dataDir); err != nil {
		log.Fatal(err)
	}
	if cmd != "" {
		args := []string{"-addr", *addr, "-data", *dataDir}
		if *allowPublic {
			args = append(args, "-allow-public")
		}
		if err := runCommand(cmd, exe, args, flag.NFlag() > 0); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	log.SetFlags(log.LstdFlags)

	store, err := openStore(filepath.Join(*dataDir, "results.json"))
	if err != nil {
		log.Fatalf("无法读取测速记录：%v", err)
	}
	if err := store.checkWritable(); err != nil {
		log.Printf("注意：数据目录写不进去，能测速但存不了记录：%v", err)
	}
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("无法监听 %s：%v", *addr, err)
	}
	srv := &http.Server{
		Handler:           newServer(store, static, *allowPublic),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	log.Printf("lanspeed %s 已启动，在同一局域网的设备上打开：", version)
	urls := accessURLs(ln.Addr())
	for _, u := range urls {
		log.Printf("  %s", u)
	}
	if err := notifyReady(exe, urls); err != nil {
		log.Fatal(err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		srv.Close() // 测速流没有保留价值，直接断开
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	log.Print("已停止")
}
