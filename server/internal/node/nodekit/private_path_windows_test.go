package nodekit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestVerifyPrivateDirRejectsBroadInheritedDACL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "broad")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// Grant Authenticated Users (AU) modify access — simulating CodexSandboxUsers inheritance.
	broadSD, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + u.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;OICI;0x1301bf;;;AU)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := broadSD.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPrivateDirDACL(dir); err == nil || !strings.Contains(err.Error(), "disallowed account SID") {
		t.Fatalf("VerifyPrivateDirDACL on broad dir = %v, want disallowed account SID error", err)
	}
	// EnsurePrivateDir heals the directory by replacing its DACL with user + SYSTEM only.
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatalf("EnsurePrivateDir heal: %v", err)
	}
	if err := VerifyPrivateDirDACL(dir); err != nil {
		t.Fatalf("VerifyPrivateDirDACL after heal: %v", err)
	}
}

func TestVerifyDACLSIDsRules(t *testing.T) {
	allowed := map[string]bool{
		"S-1-5-21-1-2-3-1001": true,
		"SY":                  true,
		"S-1-5-18":            true,
	}
	if err := VerifyDACLSIDs("D:P(A;OICI;FA;;;S-1-5-21-1-2-3-1001)(A;OICI;FA;;;SY)", allowed, true); err != nil {
		t.Fatalf("valid protected dir SDDL rejected: %v", err)
	}
	if err := VerifyDACLSIDs("D:AI(A;ID;FA;;;S-1-5-21-1-2-3-1001)(A;ID;FA;;;SY)", allowed, false); err != nil {
		t.Fatalf("valid inherited socket file SDDL rejected: %v", err)
	}
	for _, tc := range []struct {
		name      string
		sddl      string
		protected bool
	}{
		{"unprotected_dir", "D:AI(A;OICI;FA;;;S-1-5-21-1-2-3-1001)(A;OICI;FA;;;SY)", true},
		{"sandbox_group_sid", "D:P(A;OICI;FA;;;S-1-5-21-1-2-3-1001)(A;OICI;FA;;;SY)(A;OICI;0x1301bf;;;S-1-5-21-9-9-9-2000)", true},
		{"authenticated_users", "D:AI(A;ID;FA;;;S-1-5-21-1-2-3-1001)(A;ID;FA;;;AU)", false},
		{"administrators", "D:P(A;OICI;FA;;;S-1-5-21-1-2-3-1001)(A;OICI;FA;;;BA)", true},
		{"deny_ace", "D:P(D;;FA;;;S-1-5-21-1-2-3-1001)", true},
		{"no_dacl", "O:SYG:SY", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := VerifyDACLSIDs(tc.sddl, allowed, tc.protected); err == nil {
				t.Fatalf("VerifyDACLSIDs(%q) = nil, want error", tc.sddl)
			}
		})
	}
}

func TestPrivateDACLResolvesAliasesWithoutExpandingAllowedPrincipals(t *testing.T) {
	sd, err := windows.SecurityDescriptorFromString("O:LA")
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{owner.String(): true, "S-1-5-18": true}
	if err := VerifyDACLSIDs("D:P(A;;FA;;;LA)(A;;FA;;;SY)", allowed, true); err != nil {
		t.Fatalf("canonical aliases of allowed principals were rejected: %v", err)
	}
	for _, trustee := range []string{"BA", "BU", "WD", "S-1-5-21-1-2-3-9999"} {
		if err := VerifyDACLSIDs("D:P(A;;FA;;;"+trustee+")", allowed, true); err == nil {
			t.Fatalf("foreign principal alias %q was admitted", trustee)
		}
	}
}
