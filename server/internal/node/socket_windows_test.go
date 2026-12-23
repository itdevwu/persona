//go:build windows

package node

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

func TestPrivateSocketDirEnforcesUserAndSystemProtectedDACL(t *testing.T) {
	root := readonlySocketTestDir(t)
	sockDir := PrivateSocketDir(root)
	if err := nodekit.EnsurePrivateDir(sockDir); err != nil {
		t.Fatalf("EnsurePrivateDir: %v", err)
	}
	if err := nodekit.VerifyPrivateDirDACL(sockDir); err != nil {
		t.Fatalf("VerifyPrivateDirDACL: %v", err)
	}

	// Bind an AF_UNIX socket inside the protected subdirectory and verify round-trip traffic
	// plus clean rebuild after shutdown (matching the shutdown preflight case).
	sockPath := PrivateSocketPath(root, "node.sock")
	ln, err := ListenPrivateUnixSocket(sockPath)
	if err != nil {
		t.Fatalf("ListenPrivateUnixSocket: %v", err)
	}
	if err := VerifyPrivateSocketDACL(sockPath); err != nil {
		_ = ln.Close()
		t.Fatalf("VerifyPrivateSocketDACL: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		c, aerr := ln.Accept()
		if aerr != nil {
			done <- aerr
			return
		}
		defer c.Close()
		buf := make([]byte, 32)
		n, rerr := c.Read(buf)
		if rerr != nil && rerr != io.EOF {
			done <- rerr
			return
		}
		_, werr := c.Write(append([]byte("ECHO:"), buf[:n]...))
		done <- werr
	}()

	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		_ = ln.Close()
		t.Fatalf("dial AF_UNIX socket: %v", err)
	}
	if _, err := conn.Write([]byte("hello-dacl")); err != nil {
		_ = conn.Close()
		_ = ln.Close()
		t.Fatal(err)
	}
	reply := make([]byte, 32)
	n, err := conn.Read(reply)
	_ = conn.Close()
	if err != nil && err != io.EOF {
		_ = ln.Close()
		t.Fatal(err)
	}
	if got := string(reply[:n]); got != "ECHO:hello-dacl" {
		_ = ln.Close()
		t.Fatalf("echo = %q, want ECHO:hello-dacl", got)
	}
	if err := <-done; err != nil {
		_ = ln.Close()
		t.Fatalf("server handler: %v", err)
	}

	// Close the outgoing listener (leaving the socket file as SetUnlinkOnClose(false) does)
	// and verify a replacement node cleanly removes the stale file and rebinds on Spawn handover.
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	ln2, err := ListenPrivateUnixSocket(sockPath)
	if err != nil {
		t.Fatalf("rebuild ListenPrivateUnixSocket after close: %v", err)
	}
	defer ln2.Close()
	if err := VerifyPrivateSocketDACL(sockPath); err != nil {
		t.Fatalf("VerifyPrivateSocketDACL after rebuild: %v", err)
	}
}

func TestResidentUsesIsolatedWindowsSocketWithProtectedDACL(t *testing.T) {
	dir, err := os.MkdirTemp("", "node-win-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("PERSONA_HOME", dir)

	wantSock := filepath.Join(dir, "run", "sock", "node.sock")
	if got := nodeclient.SocketPath(); got != wantSock {
		t.Fatalf("nodeclient.SocketPath() = %q, want %q", got, wantSock)
	}

	ctx := t.Context()
	config := DefaultLocalConfig()
	tr, err := OpenResidentTransport(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	rh := NewRuntimeHost("test", config.DataDir, config.RuntimePath)
	_, stop := tr.sockets.startLocal(ctx, config, rh, newStandby(nil, t.Logf), t.Logf)
	defer stop()
	if tr.sockets.binding(wantSock) == nil {
		t.Fatal("the resident did not bind the isolated endpoint")
	}
	if err := nodekit.VerifyPrivateDirDACL(filepath.Dir(wantSock)); err != nil {
		t.Fatalf("VerifyPrivateDirDACL: %v", err)
	}
	if err := VerifyPrivateSocketDACL(wantSock); err != nil {
		t.Fatalf("VerifyPrivateSocketDACL: %v", err)
	}
}
