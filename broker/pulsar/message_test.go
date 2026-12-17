//go:build pulsar

package pulsar

import (
	"testing"
	"time"

	pulsar "github.com/apache/pulsar-client-go/pulsar"
)

// fakePulsarMsg satisfies pulsar.Message by embedding the interface; only the
// accessors pulsarToBackendMessageAt reads are implemented.
type fakePulsarMsg struct {
	pulsar.Message
	props   map[string]string
	key     string
	publish time.Time
	event   time.Time
}

func (f fakePulsarMsg) Properties() map[string]string { return f.props }
func (f fakePulsarMsg) Payload() []byte               { return []byte("x") }
func (f fakePulsarMsg) Key() string                   { return f.key }
func (f fakePulsarMsg) PublishTime() time.Time        { return f.publish }
func (f fakePulsarMsg) EventTime() time.Time          { return f.event }

func TestPulsarToBackendMessage_RemainingTTL(t *testing.T) {
	now := time.Unix(10_000, 0)
	got := pulsarToBackendMessageAt(fakePulsarMsg{
		props:   map[string]string{propTTLMs: "60000", "message-id": "m1", "env": "prod"},
		publish: now.Add(-15 * time.Second),
	}, now)

	if got.TTL != 45000 {
		t.Errorf("TTL = %d ms, want 45000 (60s minus 15s age)", got.TTL)
	}
	if _, leaked := got.Properties[propTTLMs]; leaked {
		t.Error("the internal ttl-ms header must not leak into Properties")
	}
	if got.Properties["env"] != "prod" {
		t.Errorf("user property lost: %v", got.Properties)
	}
}

func TestPulsarToBackendMessage_TimestampPrefersEventTime(t *testing.T) {
	now := time.Unix(10_000, 0)
	event := now.Add(-time.Hour)
	publish := now.Add(-time.Minute)
	props := map[string]string{"message-id": "m1"}

	if got := pulsarToBackendMessageAt(fakePulsarMsg{props: props, publish: publish, event: event}, now); !got.Timestamp.Equal(event) {
		t.Errorf("Timestamp = %v, want the event time %v", got.Timestamp, event)
	}
	if got := pulsarToBackendMessageAt(fakePulsarMsg{props: props, publish: publish}, now); !got.Timestamp.Equal(publish) {
		t.Errorf("Timestamp = %v, want the publish time %v when no event time is set", got.Timestamp, publish)
	}
}
