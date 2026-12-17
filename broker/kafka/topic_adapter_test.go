//go:build kafka

package kafka

import (
	"testing"
	"time"

	kafka "github.com/segmentio/kafka-go"
)

func TestConvertKafka_RemainingTTLAndTimestamp(t *testing.T) {
	now := time.Unix(10_000, 0)
	created := now.Add(-20 * time.Second)
	got := convertKafkaToBackendMessageAt(&kafka.Message{
		Topic: "t", Value: []byte("x"), Time: created,
		Headers: []kafka.Header{{Key: propTTL, Value: []byte("60000")}, {Key: "env", Value: []byte("prod")}},
	}, false, now)

	if got.TTL != 40000 {
		t.Errorf("TTL = %d ms, want 40000 (60s minus 20s age)", got.TTL)
	}
	if !got.Timestamp.Equal(created) {
		t.Errorf("Timestamp = %v, want record time %v", got.Timestamp, created)
	}
	if _, leaked := got.Properties[propTTL]; leaked {
		t.Error("the internal ttl header must not leak into Properties")
	}
	if got.Properties["env"] != "prod" {
		t.Errorf("user header lost: %v", got.Properties)
	}
}

func TestConvertKafka_NoTTLHeader(t *testing.T) {
	got := convertKafkaToBackendMessageAt(&kafka.Message{Value: []byte("x"), Time: time.Unix(1, 0)}, false, time.Unix(100, 0))
	if got.TTL != 0 {
		t.Errorf("TTL = %d, want 0", got.TTL)
	}
}

func TestConvertKafka_GarbageTTLHeaderIsDroppedNotFatal(t *testing.T) {
	got := convertKafkaToBackendMessageAt(&kafka.Message{
		Value: []byte("x"), Headers: []kafka.Header{{Key: propTTL, Value: []byte("soon")}},
	}, false, time.Unix(100, 0))
	if got.TTL != 0 {
		t.Errorf("TTL = %d, want 0", got.TTL)
	}
}
