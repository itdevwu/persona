package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const version = "0.1.0"

// Program is the standalone capture entry point. Init publishes the real
// record-backed Service before page or shortcut callbacks can use it. Without
// the capability, exact grants and trusted bindings the UI stays honestly
// unavailable; there is no process-memory fallback.
func Program() ext.Program { return programWithService(nil) }

func programWithService(service *Service) ext.Program {
	var current atomic.Pointer[Service]
	if service != nil {
		current.Store(service)
	}
	var runOnce sync.Once
	start := func(ctx context.Context, svc *Service, capabilities []string) {
		if svc == nil {
			return
		}
		svc.quickKnown.Store(true)
		svc.quickSupported.Store(quickCapabilitySupported(capabilities))
		runOnce.Do(func() { go svc.Run(ctx) })
	}
	ui := newPageFromPointer(&current)
	return ext.Program{
		ID:       "captures",
		Version:  version,
		Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			if injected := current.Load(); injected != nil {
				if init != nil {
					start(ctx, injected, init.Hub.Capabilities)
				}
				return nil, nil
			}
			if init == nil || hub == nil || !recordsInitialized(init) {
				return nil, nil
			}
			scope := Scope{Owner: init.Hub.OwnerRef, Installation: init.Hub.InstallationRef}
			store, err := newHubRecordStore(hub, scope)
			if err != nil {
				return nil, nil
			}
			created, err := NewService(scope, store)
			if err != nil {
				return nil, nil
			}
			current.Store(created)
			start(ctx, created, init.Hub.Capabilities)
			return nil, nil
		},
		UI: map[string]ext.Page{
			InboxPage:  {Render: ui.renderInbox, Action: ui.actionInbox},
			ActiveCard: {Render: ui.renderCard},
		},
		Shortcuts: quickCaptureShortcuts(&current),
	}
}

func recordsInitialized(init *ext.Init) bool {
	if !slices.Contains(init.Hub.Capabilities, wire.HubCapabilityStorageRecords) ||
		init.Hub.OwnerRef == "" || init.Hub.InstallationRef == "" ||
		init.Granted.Storage == nil {
		return false
	}
	for _, collection := range []string{
		recordCollectionCaptures, recordCollectionOperations, recordCollectionActive,
		recordCollectionPending, recordCollectionFiled,
	} {
		if !slices.Contains(init.Granted.Storage.Records, collection) {
			return false
		}
	}
	return true
}

// Run serves the stdio protocol and answers the source manifest command used by packaging checks.
func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(manifest)
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := ext.Serve(ctx, os.Stdin, os.Stdout, Program())
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
