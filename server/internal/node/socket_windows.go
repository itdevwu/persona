//go:build windows

package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/osproc"
)

// PrivateSocketDir is the DACL-isolated subdirectory under dataDir where Windows AF_UNIX sockets
// are placed so they never inherit broader parent directory ACEs such as CodexSandboxUsers:(I)(M).
// It lives inside run/, which is already registered in docs/operations/runtime-layout.md.
func PrivateSocketDir(dataDir string) string {
	return filepath.Join(dataDir, "run", "sock")
}

// WindowsHandoverDir is the DACL-isolated directory holding persona.handover/v2 snapshots and
// Windows Spawn handover coordination records under dataDir/run/handover.
func WindowsHandoverDir(dataDir string) string {
	return filepath.Join(dataDir, "run", "handover")
}

// PrivateSocketPath returns the full path of socket name inside PrivateSocketDir(dataDir).
func PrivateSocketPath(dataDir, name string) string {
	return filepath.Join(PrivateSocketDir(dataDir), name)
}

// VerifyPrivateSocketDACL fails closed if path's DACL grants access to any account other than the
// current user and SYSTEM. A socket file created inside a protected PrivateSocketDir inherits
// exclusively those two ACEs with zero bind-to-DACL TOCTOU window.
func VerifyPrivateSocketDACL(path string) error {
	return nodekit.VerifyPrivateFileDACL(path)
}

// PrepareWindowsSocketDirs prepares and verifies both the isolated socket directory (run/sock)
// and the handover snapshot directory (run/handover) before the Windows resident node binds any
// AF_UNIX socket or reads/writes handover state.
func PrepareWindowsSocketDirs(dataDir string) error {
	if err := nodekit.EnsurePrivateDir(PrivateSocketDir(dataDir)); err != nil {
		return fmt.Errorf("prepare private socket directory: %w", err)
	}
	if err := nodekit.EnsurePrivateDir(WindowsHandoverDir(dataDir)); err != nil {
		return fmt.Errorf("prepare handover directory: %w", err)
	}
	return nil
}

// prepareNodeSocketDir creates and locks the parent directory of node.sock on Windows with a
// protected current-user + SYSTEM DACL BEFORE bind() so there is zero bind-to-DACL TOCTOU window.
func prepareNodeSocketDir(path string) error {
	return nodekit.EnsurePrivateDir(filepath.Dir(path))
}

// verifyNodeSocketDACL fails closed if a newly bound Windows node.sock exposes any ACE outside
// the current user and SYSTEM.
func verifyNodeSocketDACL(path string) error {
	return VerifyPrivateSocketDACL(path)
}

// ListenPrivateUnixSocket creates and locks the parent directory DACL before binding an AF_UNIX
// listener at path, cleans any stale non-live socket file, and verifies the resulting socket's
// DACL fails closed against foreign ACEs.
func ListenPrivateUnixSocket(path string) (*osproc.UnixListener, error) {
	if err := nodekit.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := removeStaleUnixSocket(path); err != nil {
		return nil, err
	}
	raw, err := osproc.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	ul := raw.(*osproc.UnixListener)
	ul.SetUnlinkOnClose(false)
	if err := VerifyPrivateSocketDACL(path); err != nil {
		_ = ul.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return ul, nil
}

func connectionRefused(err error) bool { return errors.Is(err, windows.WSAECONNREFUSED) }

func prepareResidentSocketDirs(dataDir string) error { return PrepareWindowsSocketDirs(dataDir) }

func sweepLegacyResidentSocket(ctx context.Context, config LocalConfig) {
	sweepResidentSockets(ctx, filepath.Join(config.DataDir, "node.sock"))
}

// The resident calls this with the run lock held and the listeners closed.
func sweepResidentSockets(ctx context.Context, paths ...string) {
	for _, path := range paths {
		fi, err := socketEntry(path)
		if err == nil && fi != nil {
			if err = probeSocket(ctx, path, nil); err == nil {
				err = removeSocketEntry(path, fi)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "node: clean socket %s: %v\n", path, err)
		}
	}
}

func (t *ResidentTransport) PrepareSpawnClose() {
	if t != nil {
		config := t.config
		t.sockets.close(func() {
			sweepResidentSockets(context.Background(), config.AttachPath, config.HookPath, config.RuntimePath)
			sweepLegacyResidentSocket(context.Background(), config)
		})
	}
}

func removeStaleUnixSocket(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if c, err := net.DialTimeout("unix", path, 200*time.Millisecond); err == nil {
		_ = c.Close()
		return fmt.Errorf("socket %s is already served by a live process", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
