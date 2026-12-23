package codexhooks

import (
	"bytes"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
)

const (
	// LauncherBase is the legacy launcher name kept recognizable so installs
	// from earlier builds can remove it during upgrade.
	LauncherBase = "persona-codex-hook"
	// CompatibleBase is recognized by N-1 nodes as a Persona binary. Keeping the
	// stable launcher under this name lets an old installer clean it up on rollback.
	CompatibleBase = "personad"
	launcherDir    = "codex-hook"
	targetName     = "persona-codex-hook-target"
)

var accountHome = func() string {
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

func launcherName() string {
	if runtime.GOOS == "windows" {
		return CompatibleBase + ".cmd"
	}
	return CompatibleBase
}

func commandName() string {
	if runtime.GOOS == "windows" {
		return CompatibleBase
	}
	return launcherName()
}

func programExeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func launcherScript() []byte {
	if runtime.GOOS == "windows" {
		return []byte("@echo off\r\n" +
			"setlocal\r\n" +
			"for /f \"tokens=2 delims=:.\" %%c in ('chcp') do set \"PERSONA_CODEX_HOOK_CP=%%c\"\r\n" +
			"chcp 65001 >nul\r\n" +
			"set \"PERSONA_CODEX_HOOK_TARGET=%~dp0" + targetName + "\"\r\n" +
			"set /p PERSONA_CODEX_HOOK_BIN=<\"%PERSONA_CODEX_HOOK_TARGET%\"\r\n" +
			"chcp %PERSONA_CODEX_HOOK_CP% >nul\r\n" +
			"if not defined PERSONA_CODEX_HOOK_BIN exit /b 1\r\n" +
			"\"%PERSONA_CODEX_HOOK_BIN%\" %*\r\n" +
			"exit /b %errorlevel%\r\n")
	}
	return []byte("#!/bin/sh\n" +
		"set -eu\n" +
		"target_file=$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)/" + targetName + "\n" +
		"IFS= read -r PERSONA_CODEX_HOOK_BIN < \"$target_file\" || exit 1\n" +
		"exec \"$PERSONA_CODEX_HOOK_BIN\" \"$@\"\n")
}

// StableCommand installs or refreshes the stable launcher and returns its command. home and dir may use different spellings
// of the same linked home; the command always uses the preferred visible spelling.
func StableCommand(home, dir, bin string) (string, error) {
	home = preferredHome(home)
	dir = visiblePath(dir, home)
	bin = visiblePath(bin, home)
	if dir == "" || bin == "" {
		return "", nil
	}
	nodeBin := filepath.Join(dir, "bin", "persona-node"+programExeSuffix())
	if st, err := os.Stat(nodeBin); err == nil && st.Mode().IsRegular() {
		bin = nodeBin
	}
	binDir := filepath.Join(dir, "bin", launcherDir)
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return "", err
	}
	launcher := filepath.Join(binDir, launcherName())
	if err := writeFileIfChanged(launcher, launcherScript(), 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(binDir, targetName)
	if err := writeFileIfChanged(target, []byte(bin+"\n"), 0o600); err != nil {
		return "", err
	}
	quote := osproc.ShellQuote
	prefix := "exec "
	if runtime.GOOS == "windows" {
		quote = func(arg string) string { return `"` + arg + `"` }
		prefix = ""
	}
	commandPath := filepath.Join(binDir, commandName())
	return prefix + quote(commandPath) + " " + Command + " " + nodeclient.HomeFlag + " " + quote(dir), nil
}

func preferredHome(home string) string {
	if home == "" || !filepath.IsAbs(home) {
		return home
	}
	home = filepath.Clean(home)
	realHome, err := localpath.EvalPathLinks(home)
	if err != nil {
		return home
	}
	candidates := []string{home}
	if envHome, err := os.UserHomeDir(); err == nil && envHome != "" {
		candidates = append(candidates, envHome)
	}
	if account := accountHome(); account != "" {
		candidates = append(candidates, account)
	}
	if runtime.GOOS != "windows" {
		candidates = append(candidates, filepath.Join(string(filepath.Separator), "home", filepath.Base(realHome)))
	}
	for _, candidate := range candidates {
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		candidate = filepath.Clean(candidate)
		real, err := localpath.EvalPathLinks(candidate)
		if err == nil && real == realHome && candidate != real {
			return candidate
		}
	}
	return home
}

func visiblePath(path, home string) string {
	if path == "" || home == "" || !filepath.IsAbs(path) || !filepath.IsAbs(home) {
		return path
	}
	path, home = filepath.Clean(path), filepath.Clean(home)
	if path == home || strings.HasPrefix(path, home+string(filepath.Separator)) {
		return path
	}
	if visible := localpath.HomeSpelling(path, home); visible != "" {
		return visible
	}
	return path
}

func writeFileIfChanged(path string, body []byte, mode os.FileMode) error {
	st, err := os.Stat(path)
	if err == nil {
		current, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Equal(current, body) {
			if runtime.GOOS != "windows" && st.Mode().Perm() != mode {
				return os.Chmod(path, mode)
			}
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := writeAtomic(path, body); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(path, mode)
	}
	return nil
}

func writeAtomic(path string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, writeErr := tmp.Write(body)
	closeErr := tmp.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr == nil {
		writeErr = os.Rename(name, path)
	}
	if writeErr != nil {
		_ = os.Remove(name)
	}
	return writeErr
}
