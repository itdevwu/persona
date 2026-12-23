package assembly

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// NotifyLogPorts are the broadcast, delivery-follow-up, to-do and schedule questions the notifications log asks. The
// exported alias names an unexported constructor record, keeping the composition API explicit without adding an
// exported-field record to the domain ratchet.
type NotifyLogPorts = notifyLogPorts

type notifyLogPorts struct {
	NotificationsChanged func(ctx context.Context)
	DeliveryFollowUp     func(ctx context.Context, id assistantwire.NotificationID)
	DeliveryFollowUpSoon func(ctx context.Context, id assistantwire.NotificationID)
	SessionTodo          func(ctx context.Context, machine, session string) (string, bool)
	MainConversation     func(ctx context.Context) string
	LockedSchedule       func(ctx context.Context) (*schedule.Schedule, error)
}

// NewNotifyLog constructs the notifications log on the root's narrow ports. mu and items are the Service's book lock
// and records, shared with the root's delivery follow-ups, owner quotes and snapshot read.
func NewNotifyLog(base platform.Base, routes platform.Routes, p NotifyLogPorts, mu *sync.Mutex, items *[]assistantwire.NotificationRecord) *notifylog.Component {
	return notifylog.New(notifyLogHost{Base: base, Routes: routes, notifyLogPorts: p}, mu, items)
}

type notifyLogHost struct {
	platform.Base
	platform.Routes
	notifyLogPorts
}

var _ notifylog.Host = notifyLogHost{}

func (h notifyLogHost) NotificationsChanged(ctx context.Context) {
	h.notifyLogPorts.NotificationsChanged(ctx)
}

func (h notifyLogHost) DeliveryFollowUp(ctx context.Context, id assistantwire.NotificationID) {
	h.notifyLogPorts.DeliveryFollowUp(ctx, id)
}

func (h notifyLogHost) DeliveryFollowUpSoon(ctx context.Context, id assistantwire.NotificationID) {
	h.notifyLogPorts.DeliveryFollowUpSoon(ctx, id)
}

func (h notifyLogHost) SessionTodo(ctx context.Context, machine, session string) (string, bool) {
	return h.notifyLogPorts.SessionTodo(ctx, machine, session)
}

func (h notifyLogHost) MainConversation(ctx context.Context) string {
	return h.notifyLogPorts.MainConversation(ctx)
}

func (h notifyLogHost) LockedSchedule(ctx context.Context) (*schedule.Schedule, error) {
	return h.notifyLogPorts.LockedSchedule(ctx)
}

// RegisterNotifyLog registers the notification list, acknowledgement and detached-surface watermark routes through
// the kernel.
func RegisterNotifyLog(reg *seam.Registry, component *notifylog.Component) {
	reg.Register(notifyLogModule{component: component})
}

type notifyLogModule struct{ component *notifylog.Component }

func (m notifyLogModule) Name() seam.ModuleName { return seam.NewModuleName("notifications-log") }

func (m notifyLogModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
}
