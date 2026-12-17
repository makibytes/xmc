//go:build azure

package azuresb

import (
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports.
func TestAzure_ReportsDeclaredCapabilities(t *testing.T) {
	now := time.Unix(10_000, 0)
	subject := "orders"
	enq := now.Add(-10 * time.Second)
	ttl := 60 * time.Second
	expires := enq.Add(ttl)
	got := backends.PopulatedFields(sbToBackendMessageAt(&azservicebus.ReceivedMessage{
		Body: []byte("x"), Subject: &subject, EnqueuedTime: &enq, TimeToLive: &ttl, ExpiresAt: &expires,
	}, now))
	if got != backends.CapsAzure.Reports {
		t.Errorf("adapter reports %q, CapsAzure.Reports declares %q", got, backends.CapsAzure.Reports)
	}
}
