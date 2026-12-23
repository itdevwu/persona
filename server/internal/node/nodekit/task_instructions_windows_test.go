package nodekit

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestTaskInstructionFileReplacesBroadDACL(t *testing.T) {
	dir := t.TempDir()
	const rules = "Keep scope."
	file, err := WriteTaskInstructionFile(dir, rules)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPrivateDirDACL(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	sddl, err := privateDirSDDL()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl + "(A;;FR;;;AU)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := WriteTaskInstructionFile(dir, rules); err != nil || got != file {
		t.Fatalf("replace public cache entry: %q, %v", got, err)
	}
	if err := VerifyPrivateFileDACL(file); err != nil {
		t.Fatal(err)
	}
}
