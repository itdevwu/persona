package sessioncache

import (
	"testing"
)

func TestProjectOfAndFolderName(t *testing.T) {
	for path, want := range map[string]string{
		"/home/me/code/app": "app", "/home/me/code/app/": "app", "/": "/", "app": "app",
		`C:\Users\me\code\App`: "App", `C:\Users\me\code\App\`: "App", `c:/code/app`: "app", `C:\code/mixed\app`: "app",
		`C:\`: "C:", `\\server\share\app`: "app", "/home/me/odd\\name": "odd\\name", "/home/me/C:\\x": "C:\\x",
	} {
		if got := FolderName(path); got != want {
			t.Errorf("FolderName(%q) = %q, want %q", path, got, want)
		}
	}
	for _, c := range []struct{ path, origin, id, name string }{
		{"/code/checkout", "git.example.com/Team/App", "git:git.example.com/team/app", "App"},
		{"/code/checkout", "account-0123456789abcdef0123456789abcdef@git.example.com/team/app", "git:account-0123456789abcdef0123456789abcdef@git.example.com/team/app", "app"},
		{`C:\code\Notes`, "", "dir:notes", "Notes"},
		{"/home/me/笔记", "", "dir:笔记", "笔记"},
	} {
		if id, name := ProjectOf(c.path, c.origin); id != c.id || name != c.name {
			t.Errorf("ProjectOf(%q, %q) = %q, %q", c.path, c.origin, id, name)
		}
	}
}
