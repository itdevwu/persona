package managerhost_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The device the hub found may approve a hand-off card reaches the manager's routes in the request's context, from
// the relayed request's own field only: a header of any name does not put one there.
func TestHandoffApproverComesFromTheHubOnly(t *testing.T) {
	var got []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, ok := assistantwire.HandoffApproverOf(r.Context())
		got = append(got, fmt.Sprintf("%v %s %s", ok, a.DeviceID, a.DeviceName))
	})
	forged := map[string][]string{"X-Persona-Handoff-Approver": {`{"device_id":"d9"}`}, "Handoff_approver": {"d9"}}
	for _, req := range []assistantwire.HTTPRequest{
		{Method: "POST", Path: "/api/v1/interactions/ix/resolve", Header: forged},
		{Method: "POST", Path: "/api/v1/interactions/ix/resolve", HandoffApprover: &assistantwire.HandoffApprover{DeviceID: "d1", DeviceName: "iPhone"}},
		{Method: "POST", Path: "/api/v1/interactions/ix/resolve", HandoffApprover: &assistantwire.HandoffApprover{}},
	} {
		if _, err := managerhost.ServeRelayedHTTP(context.Background(), h, req, func(r *http.Request) *http.Request { return r }, nil); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"false  ", "true d1 iPhone", "false  "}; !slices.Equal(got, want) {
		t.Fatalf("approvers %q, want %q", got, want)
	}
}
