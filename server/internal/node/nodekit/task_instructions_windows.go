package nodekit

import "os"

func prepareTaskInstructionDir(dir string) error { return EnsurePrivateDir(dir) }

func privateTaskInstructionPath(path string, _ os.FileInfo) bool {
	return VerifyPrivateFileDACL(path) == nil
}
