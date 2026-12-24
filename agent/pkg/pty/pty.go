//go:build !windows

package pty

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	opty "github.com/creack/pty"
	"github.com/nezhahq/agent/pkg/util"
)

var _ IPty = (*Pty)(nil)

var defaultShells = []string{"zsh", "fish", "bash", "sh"}

type Pty struct {
	// tty 是 PTY 主端，尺寸等 ioctl 走它。
	tty *os.File
	// transfer 是读写用的句柄，见 interruptibleTransferFile。
	transfer  *os.File
	cmd       *exec.Cmd
	closeOnce sync.Once
	closeErr  error
}

func DownloadDependency() error {
	return nil
}

func Start() (IPty, error) {
	var shellPath string
	for _, sh := range defaultShells {
		shellPath, _ = exec.LookPath(sh)
		if shellPath != "" {
			break
		}
	}
	if shellPath == "" {
		return nil, errors.New("没有可用终端")
	}
	cmd := exec.Command(shellPath) // #nosec
	cmd.Env = terminalEnvironment(os.Environ())
	tty, err := opty.StartWithSize(cmd, &opty.Winsize{
		Cols: defaultTerminalCols,
		Rows: defaultTerminalRows,
	})
	if err != nil {
		return nil, err
	}
	return &Pty{tty: tty, transfer: interruptibleTransferFile(tty), cmd: cmd}, nil
}

func terminalEnvironment(base []string) []string {
	overrides := map[string]string{
		"TERM":         "xterm-256color",
		"COLORTERM":    "truecolor",
		"TERM_PROGRAM": "Nezha",
	}
	environment := make([]string, 0, len(base)+len(overrides))
	for _, item := range util.ChildEnvironment(base) {
		key, _, found := strings.Cut(item, "=")
		if _, overridden := overrides[key]; found && overridden {
			continue
		}
		environment = append(environment, item)
	}
	for _, key := range []string{"TERM", "COLORTERM", "TERM_PROGRAM"} {
		environment = append(environment, key+"="+overrides[key])
	}
	return environment
}

func (pty *Pty) Write(p []byte) (n int, err error) {
	return pty.transfer.Write(p)
}

func (pty *Pty) Read(p []byte) (n int, err error) {
	return pty.transfer.Read(p)
}

func (pty *Pty) Getsize() (uint16, uint16, error) {
	ws, err := terminalWindowSize(pty.tty)
	if err != nil {
		return 0, 0, err
	}
	return ws.Cols, ws.Rows, nil
}

func (pty *Pty) Setsize(cols, rows uint32) error {
	return setTerminalWindowSize(pty.tty, &opty.Winsize{
		Cols: uint16(cols),
		Rows: uint16(rows),
	})
}

// resolveGroupKillPgid 返回可安全用于 Kill(-pgid) 的进程组 id。
// Getpgid 失败或返回非正值时回 0，表示"不要发组 kill"——绝不能让
// Kill(-0, SIGKILL) 打到调用者自己所在的进程组而把 agent 一起杀掉
// （等价于 processgroup 包里 fix #123 的安全契约）。
func resolveGroupKillPgid(pid int) int {
	pgid, err := syscall.Getpgid(pid)
	if err != nil || pgid <= 0 {
		return 0
	}
	return pgid
}

const ptyChildWaitTimeout = 2 * time.Second

func (pty *Pty) killChildProcess(c *exec.Cmd) error {
	if c == nil || c.Process == nil {
		return nil
	}
	if pgid := resolveGroupKillPgid(c.Process.Pid); pgid > 0 && pgid == c.Process.Pid {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	} else {
		_ = c.Process.Kill()
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	timer := time.NewTimer(ptyChildWaitTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return context.DeadlineExceeded
	}
}

func (pty *Pty) Close() error {
	pty.closeOnce.Do(func() {
		if pty.cmd != nil && pty.cmd.Process != nil {
			// Closing the master first can make the shell exit before it relays HUP.
			stopTerminalJobs(pty.cmd.Process.Pid)
		}
		// Kill the shell process group next so the slave PTY closes and releases
		// any blocked Read, then close the transfer handle and master tty.
		killErr := pty.killChildProcess(pty.cmd)
		var transferErr, ttyErr error
		if pty.transfer != nil && pty.transfer != pty.tty {
			_ = pty.transfer.SetReadDeadline(time.Now())
			transferErr = pty.transfer.Close()
		}
		if pty.tty != nil {
			_ = pty.tty.SetReadDeadline(time.Now())
			ttyErr = pty.tty.Close()
		}
		pty.closeErr = errors.Join(transferErr, ttyErr, killErr)
	})
	return pty.closeErr
}
