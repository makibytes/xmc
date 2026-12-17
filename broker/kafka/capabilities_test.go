//go:build kafka

package kafka

import (
	"testing"
	"time"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/segmentio/kafka-go"
)

// The declared capabilities must match what the adapter really reports.
func TestKafka_ReportsDeclaredCapabilities(t *testing.T) {
	now := time.Unix(10_000, 0)
	msg := &kafka.Message{
		Topic: "t", Key: []byte("k"), Value: []byte("v"), Time: now.Add(-time.Second),
		Headers: []kafka.Header{{Key: propTTL, Value: []byte("60000")}},
	}
	got := backends.PopulatedFields(convertKafkaToBackendMessageAt(msg, false, now))
	if got != backends.CapsKafka.Reports {
		t.Errorf("adapter reports %q, CapsKafka.Reports declares %q", got, backends.CapsKafka.Reports)
	}
}
