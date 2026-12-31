//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func tryLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// spawn 启动后台进程。锁随文件描述符一起交给它：3 是状态文件，4 是启动通知。
func spawn(cmd *exec.Cmd, lock, ready *os.File) error {
	cmd.Env = append(os.Environ(), daemonEnv+"=4")
	cmd.ExtraFiles = []*os.File{lock, ready}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // 脱离终端，关掉 SSH 也不受影响
	return cmd.Start()
}

// holdLock 在后台进程里调用；这里的锁已经继承到了，不用再做什么。
func holdLock(string) error { return nil }

func terminate(pid int, force bool) error {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(pid, sig); err != nil {
		return fmt.Errorf("无法停止 PID %d：%w", pid, err)
	}
	return nil
}
