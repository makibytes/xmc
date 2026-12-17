//go:build pulsar

package pulsar

import (
	"testing"
	"time"

	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports.
func TestPulsar_ReportsDeclaredCapabilities(t *testing.T) {
	now := time.Unix(10_000, 0)
	got := backends.PopulatedFields(pulsarToBackendMessageAt(fakePulsarMsg{
		props:   map[string]string{propTTLMs: "60000", "message-id": "m1"},
		key:     "k",
		publish: now.Add(-time.Second),
	}, now))
	if got != backends.CapsPulsar.Reports {
		t.Errorf("adapter reports %q, CapsPulsar.Reports declares %q", got, backends.CapsPulsar.Reports)
	}
}
