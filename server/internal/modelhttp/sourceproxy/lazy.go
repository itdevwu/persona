package sourceproxy

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

type ctxSourceKey struct{}

// Lazy owns a single loopback attribution proxy created on first use.
type Lazy struct {
	mu sync.Mutex
	p  *Proxy
}

// Get returns the shared proxy, starting one lazily on first use.
func (l *Lazy) Get() (*Proxy, error) {
	if l == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.p == nil {
		p, err := New()
		if err != nil {
			return nil, err
		}
		l.p = p
	}
	return l.p, nil
}

// Existing returns the started proxy without initializing one.
func (l *Lazy) Existing() *Proxy {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.p
}

// RebindSession updates the Session ID bound to scope when the proxy is started.
func (l *Lazy) RebindSession(scope, sessionID string) bool {
	if p := l.Existing(); p != nil {
		return p.RebindSession(scope, sessionID)
	}
	return false
}

// ReleaseScope revokes scope when the proxy is started.
func (l *Lazy) ReleaseScope(scope string) {
	if p := l.Existing(); p != nil {
		p.ReleaseScope(scope)
	}
}

// ReleaseSessions revokes any leases bound to sessions when the proxy is started.
func (l *Lazy) ReleaseSessions(sessions []string) {
	if p := l.Existing(); p != nil {
		p.ReleaseSessions(sessions)
	}
}

// Close stops the proxy if one was started.
func (l *Lazy) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	p := l.p
	l.p = nil
	l.mu.Unlock()
	if p != nil {
		_ = p.Close()
	}
}

// WithSource attaches a model attribution source to ctx.
func WithSource(ctx context.Context, src modelhttp.Source) context.Context {
	return context.WithValue(ctx, ctxSourceKey{}, src)
}

// SourceFrom returns the model attribution source stored in ctx, if any.
func SourceFrom(ctx context.Context) modelhttp.Source {
	src, _ := ctx.Value(ctxSourceKey{}).(modelhttp.Source)
	return src
}

// SafeIfSet sanitizes src when Role is non-empty and preserves a zero Source
// as empty rather than coercing it to "background".
func SafeIfSet(src modelhttp.Source) modelhttp.Source {
	if src.Role == "" {
		return modelhttp.Source{}
	}
	return src.Safe()
}

// WithSessionSource attaches src bound to sid onto ctx, minting a provisional id
// via newID when sid is empty so a new session lease can be rebound after start.
func WithSessionSource(ctx context.Context, src modelhttp.Source, sid string, newID func() string) (context.Context, string) {
	src = SafeIfSet(src)
	if src.Role == "" {
		return ctx, sid
	}
	if sid == "" && newID != nil {
		sid = newID()
	}
	src.Session = sid
	return WithSource(ctx, src.Safe()), sid
}

// BackgroundSource returns a sanitized background attribution source with the normalized purpose.
func BackgroundSource(purpose string) modelhttp.Source {
	return modelhttp.Source{Role: "background", Purpose: modelhttp.NormalizePurpose(purpose)}.Safe()
}

// SourceOrBackground returns the sanitized source in ctx or a plain background source.
func SourceOrBackground(ctx context.Context) modelhttp.Source {
	if src := SourceFrom(ctx); src.Role != "" {
		return src.Safe()
	}
	return modelhttp.Source{Role: "background"}
}

// ApplyLazyMap rewrites GOOGLE_GEMINI_BASE_URL in env through l when allowlisted.
func ApplyLazyMap(l *Lazy, env map[string]string, source modelhttp.Source) (map[string]string, string, bool) {
	if l == nil || env == nil || source.Role == "" || !modelhttp.SourceAllowed(strings.TrimSpace(env["GOOGLE_GEMINI_BASE_URL"])) {
		return env, "", false
	}
	p, err := l.Get()
	if err != nil || p == nil {
		return env, "", false
	}
	return ApplyMap(p, env, source)
}

// ApplyLazyEnv rewrites GOOGLE_GEMINI_BASE_URL in env through l when allowlisted.
func ApplyLazyEnv(l *Lazy, env []string, source modelhttp.Source) ([]string, bool) {
	if l == nil || source.Role == "" || !modelhttp.SourceAllowed(strings.TrimSpace(lastEnvValue(env, "GOOGLE_GEMINI_BASE_URL"))) {
		return env, false
	}
	p, err := l.Get()
	if err != nil || p == nil {
		return env, false
	}
	out, _, ok := ApplyEnv(p, env, source)
	return out, ok
}

// PaneCommandEnv prefixes cmd with PERSONA_MODEL_SOURCE for the target shell.
func PaneCommandEnv(cmd, raw string, quote func(string) string, localEnv func(string, string, string) string, shells ...string) string {
	for _, sh := range shells {
		if strings.TrimPrefix(filepath.Base(sh), "-") == "fish" {
			return ModelSourceEnv + "=" + quote(raw) + " " + cmd
		}
	}
	return localEnv(ModelSourceEnv, raw, cmd)
}
