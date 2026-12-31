package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

const (
	lockfileFailImmediately = 0x1
	lockfileExclusive       = 0x2
	errLockViolation        = syscall.Errno(33)
	detachedProcess         = 0x8

	// Windows 的锁会挡住别人读写，所以锁在远超文件长度的位置，不影响读取内容
	lockOffsetHigh = 0x40000000
)

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	lockFileEx   = kernel32.NewProc("LockFileEx")
	unlockFileEx = kernel32.NewProc("UnlockFileEx")
)

func tryLock(f *os.File) (bool, error) {
	ol := syscall.Overlapped{OffsetHigh: lockOffsetHigh}
	r, _, err := lockFileEx.Call(f.Fd(), lockfileExclusive|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r != 0 {
		return true, nil
	}
	if errors.Is(err, errLockViolation) || errors.Is(err, syscall.ERROR_IO_PENDING) {
		return false, nil
	}
	return false, err
}

// spawn 启动后台进程。Windows 的锁不能继承，这里先放开，由后台进程自己重新加锁。
func spawn(cmd *exec.Cmd, lock, ready *os.File) error {
	ol := syscall.Overlapped{OffsetHigh: lockOffsetHigh}
	if r, _, err := unlockFileEx.Call(lock.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ol))); r == 0 {
		return err
	}
	h := syscall.Handle(ready.Fd())
	if err := syscall.SetHandleInformation(h, syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT); err != nil {
		return err
	}
	cmd.Env = append(os.Environ(), daemonEnv+"="+strconv.FormatUint(uint64(h), 10))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:              detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP, // 不带窗口，关掉终端也不受影响
		AdditionalInheritedHandles: []syscall.Handle{h},
	}
	return cmd.Start()
}

var heldLock *os.File // 一直引用着，避免文件被回收而丢锁

func holdLock(exe string) error {
	f, running, err := lockState(exe)
	if err != nil {
		return err
	}
	if running {
		return errors.New("已经有一个在后台运行")
	}
	heldLock = f
	return nil
}

// terminate 直接结束进程：后台进程没有窗口，收不到关闭消息；记录是先写临时文件再改名，不会损坏。
func terminate(pid int, _ bool) error {
	p, err := os.FindProcess(pid)
	if err == nil {
		err = p.Kill()
	}
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("无法停止 PID %d：%w", pid, err)
	}
	return nil
}
