package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type capturePull struct {
	request *http.Request
}

func (p *capturePull) RoundTrip(r *http.Request) (*http.Response, error) {
	p.request = r
	return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
}

func TestInitPullUsesOneHubCredentialPair(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PERSONA_HUB_URL", "https://legacy.example.com")
	t.Setenv("PERSONA_HUB_TOKEN", "legacy")
	t.Setenv("JARVIS_HUB_TOKEN", "older")
	for _, tc := range []struct {
		name               string
		hub                wire.HubInfo
		wantHost, wantAuth string
	}{
		{"scoped", wire.HubInfo{URL: "https://hub.example.com", Token: "scoped", Scopes: []string{"machines.read"}}, "hub.example.com", "Bearer scoped"},
		{"missing token", wire.HubInfo{URL: "https://hub.example.com"}, "", ""},
		{"missing URL", wire.HubInfo{Token: "scoped"}, "", ""},
		{"scopes only", wire.HubInfo{Scopes: []string{"machines.read"}}, "", ""},
		{"legacy", wire.HubInfo{}, "legacy.example.com", "Bearer legacy"},
		{"partial environment", wire.HubInfo{}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "partial environment" {
				t.Setenv("PERSONA_HUB_TOKEN", "")
			}
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{ID: "token-usage", DataDir: t.TempDir()},
				Hub:       tc.hub,
			}}
			pull := &capturePull{}
			old := http.DefaultTransport
			http.DefaultTransport = pull
			defer func() { http.DefaultTransport = old }()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if _, err := program().Init(ctx, in, nil); err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Second)
			})
			r := pull.request
			if tc.wantHost == "" {
				if r != nil {
					t.Fatal("incomplete grant used environment credentials")
				}
			} else if r == nil || r.URL.Host != tc.wantHost || r.Header.Get("Authorization") != tc.wantAuth {
				t.Fatal("pull used wrong hub credentials")
			}
		})
	}
}

func TestHardeningInitNilHubAndReinitStopsPriorLoop(t *testing.T) {
	t.Setenv("PERSONA_HUB_URL", "http://127.0.0.1:1")
	t.Setenv("PERSONA_HUB_TOKEN", "test-tok")

	p := program()
	dir := t.TempDir()
	var in ext.Init
	raw := fmt.Sprintf(`{"extension":{"data_dir":%q},"hub":{"timezone":"UTC"}}`, dir)
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Init with nil hub must not panic when rendering page (which queries GatewayAccounts).
	if _, err := p.Init(ctx, &in, nil); err != nil {
		t.Fatalf("init with nil hub: %v", err)
	}
	v, err := p.UI["token-usage"].Render(ctx, &ext.UIRequest{})
	if err != nil {
		t.Fatalf("render after nil-hub init: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("view invalid: %v", err)
	}

	// Re-Init must cancel prior sync.Loop goroutine instead of leaking one per Init.
	before := runtime.NumGoroutine()
	for i := 0; i < 10; i++ {
		if _, err := p.Init(ctx, &in, nil); err != nil {
			t.Fatalf("re-init %d: %v", i, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+4 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+4 {
		t.Fatalf("re-init leaked sync.Loop goroutines: before=%d after=%d", before, after)
	}
}
