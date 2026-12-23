//go:build !windows

package cursor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/osproc"
)

var (
	cursorUsageReadyTimeout    = 5 * time.Second
	cursorUsageReadySettle     = 200 * time.Millisecond
	errCursorUsageReadyTimeout = errors.New("cursor CLI interactive composer did not become ready")
)

const (
	cursorUsageGroupSweep  = time.Second
	cursorUsagePanelSettle = 350 * time.Millisecond
)

// defaultRunCursorUsagePTY launches a short-lived headless PTY running `cursor-agent --trust` in
// an empty temporary directory. It triggers `/usage` once the composer is ready, captures the
// rendered panel without sending any model prompt, and cleans up the process group before returning.
func defaultRunCursorUsagePTY(ctx context.Context, bin string, env []string) ([]byte, error) {
	ptyCtx, cancel := context.WithTimeout(ctx, cursorUsagePTYTimeout)
	defer cancel()

	tmp, err := os.MkdirTemp("", "persona-cursor-usage-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	cmd := exec.Command(bin, "--trust")
	cmd.Dir = tmp
	cmd.Env = append(env, "TERM=xterm-256color")

	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		return nil, err
	}
	pid := cmd.Process.Pid

	waitDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitDone)
	}()

	ptmx, err := pollableCursorPTY(master)
	_ = master.Close()
	if err != nil {
		stopCursorUsageGroup(pid, waitDone, false)
		return nil, err
	}
	chunks := make(chan []byte, 32)
	gracefulExit := false
	defer func() {
		stopCursorUsageGroup(pid, waitDone, gracefulExit)
		// Cancellation unblocks a channel send, and Close unblocks the pollable read.
		cancel()
		_ = ptmx.Close()
		for range chunks {
		}
	}()

	go func() {
		defer close(chunks)
		tmpBuf := make([]byte, 8192)
		for {
			n, rerr := ptmx.Read(tmpBuf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, tmpBuf[:n])
				select {
				case chunks <- cp:
				case <-ptyCtx.Done():
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var buf bytes.Buffer
	step := 0
	var lastChunkAt, sentUsageAt, sentEnterAt, panelReadyAt time.Time
	updatePanelReady := func() bool {
		ready := usagequota.HasCursorUsagePanelOutput(buf.Bytes())
		if !ready {
			panelReadyAt = time.Time{}
		} else if panelReadyAt.IsZero() {
			panelReadyAt = time.Now()
		}
		return ready
	}
	appendChunk := func(chunk []byte) {
		buf.Write(chunk)
		lastChunkAt = time.Now()
		if step >= 2 {
			updatePanelReady()
		}
	}
	drainOutput := func() {
		// Process the queued batch without letting a continuously redrawn screen starve the deadline.
		for range len(chunks) {
			appendChunk(<-chunks)
		}
	}
	composerSettled := func() bool {
		return time.Since(lastChunkAt) >= cursorUsageReadySettle && usagequota.HasCursorInteractiveReadyOutput(buf.Bytes())
	}
	panelSettled := func() bool {
		return updatePanelReady() && time.Since(panelReadyAt) >= cursorUsagePanelSettle
	}
	writeInput := func(input string, stillReady func() bool) (bool, error) {
		if err := ptmx.SetWriteDeadline(time.Now().Add(cursorUsageExitGrace)); err != nil {
			return false, err
		}
		drainOutput()
		if err := ptyCtx.Err(); err != nil {
			return false, err
		}
		if usagequota.HasCursorAuthPromptOutput(buf.Bytes()) {
			return false, errCursorUsageAuthPrompt
		}
		if stillReady != nil && !stillReady() {
			return false, nil
		}
		_, err := ptmx.Write([]byte(input))
		return err == nil, err
	}
	readyDeadline := time.Now().Add(cursorUsageReadyTimeout)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()

	for {
		ticked := false
		select {
		case <-ptyCtx.Done():
			return buf.Bytes(), ptyCtx.Err()
		case chunk, ok := <-chunks:
			if !ok {
				return buf.Bytes(), nil
			}
			appendChunk(chunk)
		case <-tick.C:
			ticked = true
			// A tick can win the select while a login prompt is already queued.
			drainOutput()
		}
		if usagequota.HasCursorAuthPromptOutput(buf.Bytes()) {
			return buf.Bytes(), errCursorUsageAuthPrompt
		}
		if !ticked {
			continue
		}
		if step >= 2 {
			updatePanelReady()
		}
		if err := ptyCtx.Err(); err != nil {
			return buf.Bytes(), err
		}
		now := time.Now()
		switch step {
		case 0:
			if !now.Before(readyDeadline) {
				return buf.Bytes(), errCursorUsageReadyTimeout
			}
			if !lastChunkAt.IsZero() && now.Sub(lastChunkAt) >= cursorUsageReadySettle {
				written, err := writeInput("/usage", composerSettled)
				if err != nil {
					return buf.Bytes(), err
				}
				if written {
					step = 1
					sentUsageAt = now
				}
			}
		case 1:
			lower := strings.ToLower(usagequota.CleanCursorTerminalOutput(buf.Bytes()))
			if strings.Contains(lower, "show plan") || now.Sub(sentUsageAt) >= 800*time.Millisecond {
				if _, err := writeInput("\r", nil); err != nil {
					return buf.Bytes(), err
				}
				step = 2
				sentEnterAt = now
			}
		case 2:
			if panelReadyAt.IsZero() && now.Sub(sentEnterAt) >= 900*time.Millisecond {
				lower := strings.ToLower(usagequota.CleanCursorTerminalOutput(buf.Bytes()))
				if !strings.Contains(lower, "loading usage") {
					if _, err := writeInput("\r", nil); err != nil {
						return buf.Bytes(), err
					}
					step = 3
				}
			}
		}
		if !panelReadyAt.IsZero() && now.Sub(panelReadyAt) >= cursorUsagePanelSettle {
			// Escape closes the panel, then Ctrl-C twice exits the CLI.
			written, err := writeInput("\x1b\x03\x03", panelSettled)
			if errors.Is(err, errCursorUsageAuthPrompt) {
				return buf.Bytes(), err
			}
			if err == nil && !written {
				continue
			}
			gracefulExit = written
			return buf.Bytes(), nil
		}
	}
}

func pollableCursorPTY(master *os.File) (*os.File, error) {
	// The PTY setup uses Fd for ioctls, which can leave the original os.File in blocking mode.
	// Register a nonblocking descriptor with the Go poller before starting the reader.
	fd, err := unix.FcntlInt(master.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	ptmx := os.NewFile(uintptr(fd), master.Name())
	if err := ptmx.SetReadDeadline(time.Time{}); err != nil {
		_ = ptmx.Close()
		return nil, err
	}
	return ptmx, nil
}

func stopCursorUsageGroup(pid int, waitDone <-chan struct{}, gracefulExit bool) {
	if !gracefulExit {
		_ = osproc.StopGroup(pid, false)
	}
	select {
	case <-waitDone:
	case <-time.After(cursorUsageExitGrace):
	}
	// Children can retain the PTY after the group leader exits.
	osproc.SweepGroup(pid, cursorUsageGroupSweep)
	select {
	case <-waitDone:
	case <-time.After(cursorUsageExitGrace):
	}
}
