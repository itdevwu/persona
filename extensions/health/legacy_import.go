package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/legacyio"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

// legacyMigrationNamespace is deliberately absent from persona-extension.json
// and from every contribution. It is reachable only as a process-protocol
// method for a Manager that started the offline converter in its frozen
// migration context; ordinary extension RPC dispatch has no route to it.
const legacyMigrationNamespace = "health_migration"

// legacyMigrationMethod is the single conversion method. It has no publish,
// commit, source-read or identity-select operation.
const legacyMigrationMethod = "convert"

// legacyMigrationTokenField is the Manager's one-time migration-context proof
// echoed in the initialize config. It is not a hub credential and grants no
// other capability.
const legacyMigrationTokenField = "migration_context"

// LegacyConverter is the pure conversion registry used by the private
// namespace and by golden/differential tests.
type LegacyConverter func(json.RawMessage) (legacyio.DomainResult, error)

var legacyConverters = map[string]LegacyConverter{
	intake.LegacyDomain:   intake.ConvertLegacy,
	strength.LegacyDomain: strength.ConvertLegacy,
	archive.LegacyDomain:  archive.ConvertLegacy,
	devices.LegacyDomain:  devices.ConvertLegacy,
}

// legacyMigrationContext is the narrowly scoped init payload. The Manager
// supplies a random per-run token and the expected target installation; the
// converter only checks that the context is present and that the batch's
// installation, when present, matches. It never receives hub callbacks.
type legacyMigrationContext struct {
	Token        string `json:"token"`
	Installation string `json:"installation,omitempty"`
}

type migrationService struct {
	context legacyMigrationContext
}

// legacyMigrationProcess reports whether this process was started in the
// dedicated offline conversion mode (a Manager-controlled argv flag). The flag
// alone grants nothing: initialize still requires the one-time context token.
func legacyMigrationProcess(args []string) bool {
	return len(args) == 1 && args[0] == "--health-legacy-migration"
}

// legacyMigrationContextFromInit reads the Manager's narrow init config.
func legacyMigrationContextFromInit(init *ext.Init) (legacyMigrationContext, bool) {
	if init == nil || len(init.Raw) == 0 {
		return legacyMigrationContext{}, false
	}
	var config struct {
		Migration *legacyMigrationContext `json:"migration_context"`
	}
	if err := json.Unmarshal(init.Raw, &config); err != nil || config.Migration == nil || config.Migration.Token == "" {
		return legacyMigrationContext{}, false
	}
	return *config.Migration, true
}

// handleMigration dispatches only convert. The handler closes over the
// verified init context and has no hub pointer or storage port.
func (svc *service) handleMigration(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if svc.migration == nil {
		return nil, ext.UnknownMethod(method)
	}
	return svc.migration.handler(ctx, method, params)
}

// ConvertLegacyForTest exposes the registry to package-main golden tests.
func ConvertLegacyForTest(domain string, raw json.RawMessage) (legacyio.DomainResult, error) {
	convert := legacyConverters[domain]
	if convert == nil {
		return legacyio.DomainResult{}, fmt.Errorf("unknown domain %q", domain)
	}
	return convert(raw)
}

func (m *migrationService) handler(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method != legacyMigrationMethod {
		return nil, ext.UnknownMethod(method)
	}
	var request struct {
		Version int    `json:"version"`
		Domain  string `json:"domain"`
		// Token echoes the initialized migration context.
		Token string          `json:"token"`
		Rows  json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "invalid migration request"}
	}
	if request.Token == "" || request.Token != m.context.Token {
		return nil, &ext.Error{Code: "permission_denied", Message: "migration context required"}
	}
	if request.Version != legacyio.FormatVersion {
		return nil, &ext.Error{Code: "invalid_params", Message: "unsupported migration format"}
	}
	convert := legacyConverters[request.Domain]
	if convert == nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "unknown migration domain"}
	}
	if m.context.Installation != "" && request.Domain == devices.LegacyDomain {
		var binding struct {
			InstallationID string `json:"installation_id"`
		}
		if err := json.Unmarshal(request.Rows, &binding); err != nil || binding.InstallationID != m.context.Installation {
			return nil, &ext.Error{Code: "permission_denied", Message: "migration installation does not match context"}
		}
	}
	result, err := convert(request.Rows)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_source", Message: err.Error()}
	}
	return struct {
		Version int               `json:"version"`
		Summary legacyio.Summary  `json:"summary"`
		Ops     []legacyio.WireOp `json:"ops"`
	}{
		Version: legacyio.FormatVersion,
		Summary: result.Summary(),
		Ops:     legacyio.WireOps(result.Ops),
	}, nil
}
