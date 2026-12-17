//go:build mqtt

package mqtt

import (
	"testing"

	"github.com/eclipse/paho.golang/paho"
	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities (MQTT 5, the default) must match what the adapter
// really reports. The 3.1.1 adapter reports nothing and rejects metadata on send.
func TestMQTT_ReportsDeclaredCapabilities(t *testing.T) {
	expiry := uint32(90)
	got := backends.PopulatedFields(convertPublish(&paho.Publish{
		Payload:    []byte("x"),
		Properties: &paho.PublishProperties{MessageExpiry: &expiry},
	}, false))
	if got != backends.CapsMQTT.Reports {
		t.Errorf("adapter reports %q, CapsMQTT.Reports declares %q", got, backends.CapsMQTT.Reports)
	}
}
