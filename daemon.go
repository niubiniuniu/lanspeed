package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 后台进程在运行期间一直锁着状态文件，一退出系统就自动解锁，不会因断电或被杀而误判为仍在运行。
// 加锁、启动、结束进程的做法各系统不同，见 daemon_unix.go 和 daemon_windows.go。

// daemonEnv 的值是启动通知管道的编号，有值就说明自己是后台进程。
const daemonEnv = "LANSPEED_DAEMON"

type daemonState struct {
	PID  int      `json:"pid"`
	Args []string `json:"args"`
}

// exePath 返回程序自身的真实路径，状态文件、日志和默认数据目录都放在它旁边。
func exePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, nil
	}
	return p, nil // Windows 的某些虚拟磁盘上解析会失败，直接用原路径
}

func statePath(exe string) string { return strings.TrimSuffix(exe, ".exe") + ".pid" }
func logPath(exe string) string   { return strings.TrimSuffix(exe, ".exe") + ".log" }

// lockState 打开状态文件并尝试加锁。running 为真表示后台进程正持有锁。
func lockState(exe string) (f *os.File, running bool, err error) {
	f, err = os.OpenFile(statePath(exe), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, false, err
	}
	ok, err := tryLock(f)
	if err != nil {
		f.Close()
		return nil, false, err
	}
	return f, !ok, nil
}

func readState(exe string) (st daemonState, err error) {
	b, err := os.ReadFile(statePath(exe))
	if err != nil {
		return st, err
	}
	if err = json.Unmarshal(b, &st); err == nil && st.PID <= 1 {
		err = errors.New("状态文件内容无效")
	}
	return st, err
}

func startDaemon(exe string, args []string) error {
	lock, running, err := lockState(exe)
	if err != nil {
		return err
	}
	defer lock.Close()
	if running {
		if st, err := readState(exe); err == nil {
			return fmt.Errorf("已经在后台运行（PID %d）", st.PID)
		}
		return errors.New("已经在后台运行")
	}
	logFile, err := os.Create(logPath(exe))
	if err != nil {
		return err
	}
	defer logFile.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()

	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	err = spawn(cmd, lock, pw)
	pw.Close()
	if err != nil {
		return err
	}
	b, _ := json.Marshal(daemonState{cmd.Process.Pid, args})
	if err = lock.Truncate(0); err == nil {
		_, err = lock.WriteAt(b, 0)
	}
	if err != nil {
		cmd.Process.Kill()
		return err
	}

	// 等后台进程监听成功；没有收到消息就断开，说明启动失败。
	urls, _ := io.ReadAll(pr)
	if len(urls) == 0 {
		cmd.Wait()
		out, _ := os.ReadFile(logPath(exe))
		return fmt.Errorf("启动失败\n%s", strings.TrimSpace(string(out)))
	}
	fmt.Printf("已在后台启动（PID %d），在同一局域网的设备上打开：\n%s日志：%s\n", cmd.Process.Pid, urls, logPath(exe))
	return nil
}

// notifyReady 由后台进程在监听成功后调用。
func notifyReady(exe string, urls []string) error {
	fd, err := strconv.ParseUint(os.Getenv(daemonEnv), 10, 64)
	if err != nil {
		return nil // 前台运行
	}
	if err := holdLock(exe); err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "ready")
	for _, u := range urls {
		fmt.Fprintf(f, "  %s\n", u)
	}
	return f.Close()
}

// stopDaemon 停止后台进程，返回它原来是否在运行。
func stopDaemon(exe string) (bool, error) {
	lock, running, err := lockState(exe)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if !running {
		return false, nil
	}
	st, err := readState(exe)
	if err != nil {
		return true, err
	}
	if err := terminate(st.PID, false); err != nil {
		return true, err
	}
	for i := range 100 {
		if ok, _ := tryLock(lock); ok {
			return true, nil
		}
		if i == 50 { // 5 秒还没退出就强制结束
			terminate(st.PID, true)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true, fmt.Errorf("PID %d 没有退出", st.PID)
}

func runCommand(cmd, exe string, args []string, explicit bool) error {
	if os.Getpid() == 1 { // 容器的主进程一退出，容器就停了
		return errors.New("容器里不需要 start 等命令，去掉它直接运行即可；停止、重启请用 podman")
	}
	switch cmd {
	case "start":
		return startDaemon(exe, args)
	case "stop":
		was, err := stopDaemon(exe)
		if err != nil {
			return err
		}
		if was {
			fmt.Println("已停止")
		} else {
			fmt.Println("没有在后台运行")
		}
		return nil
	case "restart":
		// 没有另给参数就沿用上次启动时的参数
		if st, err := readState(exe); err == nil && !explicit {
			args = st.Args
		}
		if _, err := stopDaemon(exe); err != nil {
			return err
		}
		return startDaemon(exe, args)
	case "status":
		lock, running, err := lockState(exe)
		if err != nil {
			return err
		}
		lock.Close()
		if !running {
			fmt.Println("没有在后台运行")
			os.Exit(3)
		}
		st, err := readState(exe)
		if err != nil {
			return err
		}
		fmt.Printf("正在后台运行（PID %d）\n参数：%s\n", st.PID, strings.Join(st.Args, " "))
		return nil
	}
	return fmt.Errorf("不认识的命令 %q，可用：start、stop、restart、status", cmd)
}
