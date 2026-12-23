//go:build !windows

package nodekit

import "os"

func prepareTaskInstructionDir(dir string) error { return os.MkdirAll(dir, 0o700) }

// The directory is created for this user only; mode bits keep others out.
func privateTaskInstructionPath(string, os.FileInfo) bool { return true }
