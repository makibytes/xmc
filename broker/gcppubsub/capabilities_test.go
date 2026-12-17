//go:build google

package gcppubsub

import (
	"testing"
	"time"

	"cloud.google.com/go/pubsub"

	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports.
func TestGoogle_ReportsDeclaredCapabilities(t *testing.T) {
	got := backends.PopulatedFields(pubsubToBackendMessage(&pubsub.Message{
		ID: "1", Data: []byte("x"), OrderingKey: "k", PublishTime: time.Unix(10_000, 0),
	}))
	if got != backends.CapsGoogle.Reports {
		t.Errorf("adapter reports %q, CapsGoogle.Reports declares %q", got, backends.CapsGoogle.Reports)
	}
}
