package devicewire_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func checkEqual[T comparable](t *testing.T, got, want T, what string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func TestDeviceBusMethod(t *testing.T) {
	for method, want := range map[string]string{
		"file.copy":          devicewire.MethodFileCall,
		"file.zip":           devicewire.MethodFileCall,
		"file.move":          devicewire.MethodCall,
		"session.send":       devicewire.MethodCall,
		nodeproto.StopIfIdle: devicewire.MethodRetireCall,
	} {
		checkEqual(t, devicewire.BusMethod(method).Name, want, "response")
	}
}
