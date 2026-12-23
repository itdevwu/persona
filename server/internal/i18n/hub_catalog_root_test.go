package i18n_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestPendingRestartLanguages(t *testing.T) {
	if got := i18n.T(i18n.En, "hub-admin_hub.restart_add_computer", i18n.Args{"id": "box"}); got != "Add computer “box”" {
		t.Fatalf("en: %q", got)
	}
	if got := i18n.T("", "hub-admin_hub.restart_add_computer", i18n.Args{"id": "box"}); got != "添加电脑「box」" {
		t.Fatalf("default: %q", got)
	}
}
