//go:build nats

package nats

import (
	"testing"
	"time"

	natsclient "github.com/nats-io/nats.go"

	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports. A
// header named like a metadata field must not turn into one.
func TestNATS_ReportsDeclaredCapabilities(t *testing.T) {
	header := natsclient.Header{}
	for _, k := range []string{"priority", "ttl", "subject", "key", "persistent"} {
		header.Set(k, "x")
	}
	got := backends.PopulatedFields(headersToBackendMessage([]byte("x"), header, "s:1", time.Unix(10_000, 0)))
	if got != backends.CapsNATS.Reports {
		t.Errorf("adapter reports %q, CapsNATS.Reports declares %q", got, backends.CapsNATS.Reports)
	}
}
