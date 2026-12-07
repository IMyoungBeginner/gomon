// 进程终止实现：向指定 PID 发送 SIGTERM 或 SIGKILL。
//
// 安全约束：仅支持 term / kill 两种信号（不支持 STOP/CONT/renice）；PID 1、
// 面板自身进程与父进程受保护，任何情况下都不得终止。
// 终止动作由 server 层通过 model.KillAction 契约传入，本文件不依赖 server。
package collect

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"gomon/internal/model"
)

// ParseKillAction 解析终止方式，仅支持 term 与 kill。
func ParseKillAction(s string) (model.KillAction, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "term", "sigterm":
		return model.KillTerm, nil
	case "kill", "sigkill":
		return model.KillKill, nil
	default:
		return "", fmt.Errorf("不支持的终止方式 %q，仅支持 term 与 kill", s)
	}
}

// protectedPIDs 返回不允许被面板终止的进程 PID。
// 保护 PID 1 与面板自身所在进程，避免误杀导致服务中断或自身退出。
func protectedPIDs() map[int]bool {
	return map[int]bool{1: true, os.Getpid(): true, os.Getppid(): true}
}

// KillProc 终止指定进程。action 支持 term（SIGTERM）与 kill（SIGKILL）。
// 出于安全考虑，PID 1 与面板自身进程受保护，不可被终止。
func killProcess(pid int, action model.KillAction) error {
	if pid <= 0 {
		return fmt.Errorf("无效的 PID")
	}
	if protectedPIDs()[pid] {
		return fmt.Errorf("PID %d 受保护，不能终止", pid)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); err != nil {
		return fmt.Errorf("进程 %d 不存在或无权访问", pid)
	}

	sig := syscall.SIGTERM
	if action == model.KillKill {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(pid, sig); err != nil {
		if err == syscall.ESRCH {
			return fmt.Errorf("进程 %d 已退出", pid)
		}
		if err == syscall.EPERM {
			return fmt.Errorf("没有权限终止进程 %d", pid)
		}
		return fmt.Errorf("终止进程 %d 失败: %w", pid, err)
	}
	return nil
}
