package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// 后台进程继承的文件描述符：3 是上了锁的状态文件，4 用来通知“已启动”。
// 锁跟着进程走，进程一退出就自动释放，不会因断电或被杀而误判为仍在运行。
const (
	daemonEnv = "LANSPEED_DAEMON"
	readyFD   = 4
)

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
	return filepath.EvalSymlinks(p)
}

func statePath(exe string) string { return exe + ".pid" }
func logPath(exe string) string   { return exe + ".log" }

// lockState 打开状态文件并尝试加锁。running 为真表示后台进程正持有锁。
func lockState(exe string) (f *os.File, running bool, err error) {
	f, err = os.OpenFile(statePath(exe), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return f, true, nil
	}
	if err != nil {
		f.Close()
		return nil, false, err
	}
	return f, false, nil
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
	cmd.Env = append(os.Environ(), daemonEnv+"=1")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.ExtraFiles = []*os.File{lock, pw}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // 脱离终端，关掉 SSH 也不受影响
	err = cmd.Start()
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
func notifyReady(urls []string) {
	if os.Getenv(daemonEnv) == "" {
		return
	}
	f := os.NewFile(readyFD, "ready")
	for _, u := range urls {
		fmt.Fprintf(f, "  %s\n", u)
	}
	f.Close()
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
	if err := syscall.Kill(st.PID, syscall.SIGTERM); err != nil {
		return true, fmt.Errorf("无法停止 PID %d：%w", st.PID, err)
	}
	for i := range 100 {
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return true, nil
		}
		if i == 50 { // 5 秒还没退出就强制结束
			syscall.Kill(st.PID, syscall.SIGKILL)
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
