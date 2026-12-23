package nodekit

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// privateDirSDDL returns a protected Windows DACL granting inheritable full access (OI)(CI)(FA)
// exclusively to the current process's user account and NT AUTHORITY\SYSTEM.
func privateDirSDDL() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("current user token: %w", err)
	}
	return "D:P(A;OICI;FA;;;" + u.User.Sid.String() + ")(A;OICI;FA;;;SY)", nil
}

// EnsurePrivateDir creates dir (refusing symlinks/reparse points), applies a protected DACL that
// grants access exclusively to the current user and SYSTEM (stripping inherited ACEs such as
// CodexSandboxUsers), and verifies the applied DACL before returning.
func EnsurePrivateDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("private directory path is empty")
	}
	if st, err := os.Lstat(dir); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("private directory %s must not be a symlink", dir)
		}
		if !st.IsDir() {
			return fmt.Errorf("private directory %s exists and is not a directory", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sddl, err := privateDirSDDL()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return fmt.Errorf("parse private directory SDDL: %w", err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("extract private directory DACL: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		acl,
		nil,
	); err != nil {
		return fmt.Errorf("protect private directory %s: %w", dir, err)
	}
	return VerifyPrivateDirDACL(dir)
}

// VerifyPrivateDirDACL fails closed unless dir has a protected DACL (SE_DACL_PROTECTED) whose
// ACEs allow only the current user SID and SYSTEM.
func VerifyPrivateDirDACL(dir string) error {
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read DACL for %s: %w", dir, err)
	}
	control, _, err := sd.Control()
	if err != nil {
		return fmt.Errorf("read security descriptor control for %s: %w", dir, err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return fmt.Errorf("directory %s still inherits parent DACL", dir)
	}
	allowed, err := currentUserAndSystemSIDs()
	if err != nil {
		return err
	}
	return VerifyDACLSIDs(sd.String(), allowed, true)
}

// VerifyPrivateFileDACL checks that path allows only the current user and SYSTEM.
func VerifyPrivateFileDACL(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read DACL for %s: %w", path, err)
	}
	allowed, err := currentUserAndSystemSIDs()
	if err != nil {
		return err
	}
	return VerifyDACLSIDs(sd.String(), allowed, false)
}

func currentUserAndSystemSIDs() (map[string]bool, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("current user token: %w", err)
	}
	return map[string]bool{
		u.User.Sid.String(): true,
		"SY":                true,
		"S-1-5-18":          true, // NT AUTHORITY\SYSTEM canonical SID form
	}, nil
}

// VerifyDACLSIDs validates the D: section of an SDDL string: it requires at least one Allow ACE,
// forbids every non-Allow ACE, optionally requires the P (protected) flag, and fails closed if any
// ACE references a SID outside allowedSIDs.
func VerifyDACLSIDs(sddl string, allowedSIDs map[string]bool, requireProtected bool) error {
	idx := strings.Index(sddl, "D:")
	if idx < 0 {
		return fmt.Errorf("security descriptor %q contains no DACL", sddl)
	}
	rest := sddl[idx+2:]
	// Stop before any trailing SDDL section (O:, G:, S:).
	for _, marker := range []string{"O:", "G:", "S:"} {
		if cut := strings.Index(rest, marker); cut >= 0 {
			rest = rest[:cut]
		}
	}
	firstACE := strings.IndexByte(rest, '(')
	if firstACE < 0 {
		return fmt.Errorf("DACL %q contains no ACEs", sddl)
	}
	flags := rest[:firstACE]
	if requireProtected && !strings.ContainsRune(flags, 'P') {
		return fmt.Errorf("DACL %q is not protected against inheritance", sddl)
	}
	aces := rest[firstACE:]
	count := 0
	for len(aces) > 0 {
		if aces[0] != '(' {
			return fmt.Errorf("malformed ACE list in DACL %q", sddl)
		}
		end := strings.IndexByte(aces, ')')
		if end < 0 {
			return fmt.Errorf("unterminated ACE in DACL %q", sddl)
		}
		body := aces[1:end]
		parts := strings.Split(body, ";")
		if len(parts) != 6 {
			return fmt.Errorf("malformed ACE %q in DACL %q", body, sddl)
		}
		aceType, sid := parts[0], parts[5]
		if aceType != "A" {
			return fmt.Errorf("unexpected non-allow ACE %q in DACL %q", body, sddl)
		}
		allowed := allowedSIDs[sid]
		if !allowed {
			// Windows can abbreviate the current user's SID as LA. Resolve
			// aliases to their actual principal before comparing the allowlist.
			if resolved, err := windows.SecurityDescriptorFromString("O:" + sid); err == nil {
				owner, _, err := resolved.Owner()
				allowed = err == nil && owner != nil && allowedSIDs[owner.String()]
			}
		}
		if !allowed {
			return fmt.Errorf("disallowed account SID %q in DACL %q", sid, sddl)
		}
		count++
		aces = aces[end+1:]
	}
	if count == 0 {
		return fmt.Errorf("DACL %q contains zero allow ACEs", sddl)
	}
	return nil
}
