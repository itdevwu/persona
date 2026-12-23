package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/archive"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

const homeUI = "home"

// Options are the compile-time seams used by integration and tests. Production
// leaves them empty until the real feature slices and host capability checks
// are wired; in particular the default Access denies every write.
type Options struct {
	Registry *healthapi.Registry
	Access   healthapi.Access
	Clock    healthapi.Clock
	// Intake and Devices are the trusted feature slices the composition root registered. Nil fails closed with an
	// unavailable result; the program never invents local storage or a default identity for a quick action.
	Intake  *intake.Intake
	Devices *devices.Devices
}

type service struct {
	registry *healthapi.Registry
	access   healthapi.Access
	clock    healthapi.Clock
	intake   *intake.Intake
	devices  *devices.Devices

	migration     *migrationService
	migrationMode bool

	mu        sync.RWMutex
	hubLocale string
	location  *time.Location

	accessProvided bool
	quickKnown     bool
	quickSupported bool
}

func newService(options Options) *service {
	svc := &service{
		registry: options.Registry,
		access:   options.Access,
		clock:    options.Clock,
		intake:   options.Intake,
		devices:  options.Devices,

		location:       time.UTC,
		accessProvided: options.Access != nil,
		migrationMode:  legacyMigrationProcess(os.Args[1:]),
	}
	if svc.access == nil {
		svc.access = healthapi.NoAccess
	}
	if svc.clock == nil {
		svc.clock = healthapi.SystemClock{}
	}
	if svc.registry == nil {
		svc.registry = healthapi.NewRegistry()
	}
	return svc
}

// Program builds the standalone Health program with only the home route.
func Program() ext.Program { return newService(Options{}).program() }

func (svc *service) program() ext.Program {
	program := ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init:     svc.initialize,
		UI: map[string]ext.Page{
			homeUI: {Render: svc.render, Action: svc.action},
		},
		Shortcuts: svc.quickShortcuts(),
	}
	if svc.migrationMode {
		program.Namespaces = map[string]ext.Handler{
			legacyMigrationNamespace: svc.handleMigration,
		}
		// A migration-only process exposes no ordinary contribution, shortcut,
		// page or feature registration and therefore receives no storage grant
		// or business hub calls from initialize.
		program.UI = nil
		program.Shortcuts = nil
	}
	return program
}

func (svc *service) initialize(_ context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
	migration, hasMigrationContext := legacyMigrationContextFromInit(init)
	if svc.migrationMode {
		if !hasMigrationContext {
			return nil, errors.New("migration process requires a Manager migration context")
		}
		svc.migration = &migrationService{context: migration}
		return map[string]any{}, nil
	}
	if hasMigrationContext {
		return nil, errors.New("migration context requires the offline migration process mode")
	}
	locale := ""
	timezone := ""
	capabilities := []string(nil)
	var granted *wire.StoragePermission
	ownerRef, installationRef := "", ""
	if init != nil {
		locale = init.Hub.Locale
		timezone = init.Hub.Timezone
		capabilities = init.Hub.Capabilities
		granted = init.Granted.Storage
		ownerRef, installationRef = init.Hub.OwnerRef, init.Hub.InstallationRef
	}
	location := healthLocation(timezone)
	recordsReady := hub != nil && ownerRef != "" && installationRef != "" &&
		slices.Contains(capabilities, wire.HubCapabilityStorageRecords) && granted != nil
	allowedWrites := make(map[healthapi.Capability]bool)

	if recordsReady && svc.intake == nil && hasRecordCollections(granted, "entries", "operations", "state") {
		if existing, registered := svc.registry.Feature(healthapi.AreaIntake); registered {
			if current, ok := existing.Status.(*intake.Intake); ok {
				svc.intake = current
			}
		} else {
			store := intake.NewRecordStore(hub)
			current, err := intake.New(intake.Options{
				Store: store, Clock: svc.clock, Location: location, Locale: locale,
			})
			if err != nil {
				return nil, err
			}
			if err := svc.registry.Register(current.Feature()); err != nil {
				return nil, err
			}
			svc.intake = current
		}
		allowedWrites[healthapi.CapabilityIntakeWrite] = true
	}

	if recordsReady && hasRecordCollections(granted,
		"archive_samples", "archive_observations", "archive_progress", "archive_batches",
		"archive_settings", "archive_refs", "archive_parts", "archive_sweeps") {
		if _, registered := svc.registry.Feature(healthapi.AreaArchive); !registered {
			current, err := archive.New(archive.Options{
				Store: archive.NewRecordStore(hub), Clock: svc.clock, Locale: locale,
			})
			if err != nil {
				return nil, err
			}
			if err := svc.registry.Register(current.Feature()); err != nil {
				return nil, err
			}
		}
		allowedWrites[healthapi.CapabilityArchiveWrite] = true
	}

	if recordsReady && hasRecordCollections(granted,
		"strength_exercises", "strength_sets", "strength_workouts",
		"strength_plans", "strength_drafts", "strength_receipts") {
		if _, registered := svc.registry.Feature(healthapi.AreaStrength); !registered {
			current, err := strength.New(strength.Options{
				Store: strength.NewRecordStore(hub), Clock: svc.clock,
				Location: location, Locale: locale,
			})
			if err != nil {
				return nil, err
			}
			if err := svc.registry.Register(current.Feature()); err != nil {
				return nil, err
			}
		}
		allowedWrites[healthapi.CapabilityStrengthWrite] = true
	}

	if recordsReady && svc.devices == nil && hasRecordCollections(granted, "devices_tells", "devices_clients", "devices_workouts") {
		if existing, registered := svc.registry.Feature(healthapi.AreaDevices); registered {
			if current, ok := existing.Page.(*devices.Devices); ok && svc.devices == nil {
				svc.devices = current
			}
		} else {
			current, err := devices.New(devices.Options{
				Store: devices.NewRecordStore(hub), Clock: svc.clock, Locale: locale,
				InstallationID: installationRef, Transport: devices.NewRelayTransport(hub),
			})
			if err != nil {
				return nil, err
			}
			if err := svc.registry.Register(current.Feature()); err != nil {
				return nil, err
			}
			if svc.devices == nil {
				svc.devices = current
			}
		}
		allowedWrites[healthapi.CapabilityDeviceWrite] = true
	}

	if !svc.accessProvided && len(allowedWrites) > 0 {
		svc.access = healthapi.AccessFunc(func(capability healthapi.Capability) bool {
			return allowedWrites[capability]
		})
	}

	svc.mu.Lock()
	svc.hubLocale = locale
	svc.location = location
	svc.quickKnown = init != nil
	svc.quickSupported = quickCapabilitySupported(capabilities)
	svc.mu.Unlock()
	// No background loop, writer or hub call starts with this package root.
	return nil, nil
}

func hasRecordCollections(grant *wire.StoragePermission, collections ...string) bool {
	if grant == nil {
		return false
	}
	for _, collection := range collections {
		if !slices.Contains(grant.Records, collection) {
			return false
		}
	}
	return true
}

// healthLocation accepts only an explicit IANA location or numeric offset.
// Empty, invalid and the Go-only "Local" placeholder fail closed to UTC. It is
// intentionally not copied into Devices.UserTimezone: an empty device zone has
// a distinct default_utc provenance.
func healthLocation(name string) *time.Location {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "Local") {
		return time.UTC
	}
	location, err := time.LoadLocation(name)
	if err != nil || location == time.Local {
		return time.UTC
	}
	return location
}

func (svc *service) hubLanguage() string {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.hubLocale
}

func (svc *service) currentLocation() *time.Location {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	if svc.location == nil {
		return time.UTC
	}
	return svc.location
}
