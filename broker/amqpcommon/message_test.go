package amqpcommon

import (
	"testing"
	"time"

	"github.com/Azure/go-amqp"
)

func TestConvertAMQPToBackendMessage_BasicData(t *testing.T) {
	msg := amqp.NewMessage([]byte("test data"))

	result := ConvertAMQPToBackendMessage(msg, false)

	if string(result.Data) != "test data" {
		t.Errorf("Data = %q, want %q", result.Data, "test data")
	}
}

func TestConvertAMQPToBackendMessage_WithProperties(t *testing.T) {
	msg := amqp.NewMessage([]byte("test"))

	replyTo := "reply-queue"
	contentType := "application/json"

	// MessageID and CorrelationID are `any` in AMQP - they can be string, uint64, UUID, etc.
	// The AMQP library stores them as-is, not as *string.
	msg.Properties = &amqp.MessageProperties{
		MessageID:     "msg-123",
		CorrelationID: "corr-456",
		ReplyTo:       &replyTo,
		ContentType:   &contentType,
	}

	result := ConvertAMQPToBackendMessage(msg, false)

	if result.MessageID != "msg-123" {
		t.Errorf("MessageID = %q, want %q", result.MessageID, "msg-123")
	}
	if result.CorrelationID != "corr-456" {
		t.Errorf("CorrelationID = %q, want %q", result.CorrelationID, "corr-456")
	}
	if result.ReplyTo != "reply-queue" {
		t.Errorf("ReplyTo = %q, want %q", result.ReplyTo, "reply-queue")
	}
	if result.ContentType != "application/json" {
		t.Errorf("ContentType = %q, want %q", result.ContentType, "application/json")
	}
}

func TestConvertAMQPToBackendMessage_WithHeader(t *testing.T) {
	msg := amqp.NewMessage([]byte("test"))
	msg.Header = &amqp.MessageHeader{
		Durable:  true,
		Priority: 7,
	}

	result := ConvertAMQPToBackendMessage(msg, false)

	if result.Priority == nil || *result.Priority != 7 {
		t.Errorf("Priority = %v, want 7", result.Priority)
	}
	if !result.Persistent {
		t.Error("Persistent = false, want true")
	}
}

func TestConvertAMQPToBackendMessage_ApplicationProperties(t *testing.T) {
	msg := amqp.NewMessage([]byte("test"))
	msg.ApplicationProperties = map[string]any{
		"env":  "production",
		"tier": "premium",
	}

	result := ConvertAMQPToBackendMessage(msg, false)

	if result.Properties["env"] != "production" {
		t.Errorf("env property = %v, want %q", result.Properties["env"], "production")
	}
	if result.Properties["tier"] != "premium" {
		t.Errorf("tier property = %v, want %q", result.Properties["tier"], "premium")
	}
}

func TestConvertAMQPToBackendMessage_NilProperties(t *testing.T) {
	msg := amqp.NewMessage([]byte("test"))
	// Properties and Header are nil by default

	result := ConvertAMQPToBackendMessage(msg, false)

	// No header means the sender said nothing about priority: that must stay
	// "unknown" (nil), not become the lowest real priority 0 when relayed.
	if result.Priority != nil {
		t.Errorf("Priority = %d, want nil (unknown)", *result.Priority)
	}
	if result.TTL != 0 || !result.Timestamp.IsZero() || result.Subject != "" || result.Key != "" {
		t.Errorf("unset fields must stay zero: %+v", result)
	}
	if result.Persistent {
		t.Error("Persistent = true, want false")
	}
}

func TestConvertAMQPToBackendMessage_VerboseMetadata(t *testing.T) {
	msg := amqp.NewMessage([]byte("test"))
	contentType := "text/plain"
	msg.Properties = &amqp.MessageProperties{
		ContentType: &contentType,
	}
	msg.Header = &amqp.MessageHeader{Priority: 5}

	result := ConvertAMQPToBackendMessage(msg, true)

	if _, ok := result.InternalMetadata["Header"]; !ok {
		t.Error("expected Header in InternalMetadata when withMetadata=true")
	}
	if _, ok := result.InternalMetadata["MessageProperties"]; !ok {
		t.Error("expected MessageProperties in InternalMetadata when withMetadata=true")
	}
}

func TestConvertAMQPToBackendMessage_NonVerboseNoMetadata(t *testing.T) {
	msg := amqp.NewMessage([]byte("test"))
	contentType := "text/plain"
	msg.Properties = &amqp.MessageProperties{
		ContentType: &contentType,
	}

	result := ConvertAMQPToBackendMessage(msg, false)

	if len(result.InternalMetadata) != 0 {
		t.Errorf("expected empty InternalMetadata when withMetadata=false, got %d entries", len(result.InternalMetadata))
	}
}

func TestConvertAMQPToBackendMessage_SubjectGroupIDCreationTime(t *testing.T) {
	msg := amqp.NewMessage([]byte("x"))
	subject, group := "orders.created", "customer-42"
	created := time.UnixMilli(1_700_000_123_456)
	msg.Properties = &amqp.MessageProperties{Subject: &subject, GroupID: &group, CreationTime: &created}

	got := ConvertAMQPToBackendMessage(msg, false)

	if got.Subject != subject {
		t.Errorf("Subject = %q, want %q", got.Subject, subject)
	}
	if got.Key != group {
		t.Errorf("Key = %q, want group-id %q", got.Key, group)
	}
	if !got.Timestamp.Equal(created) {
		t.Errorf("Timestamp = %v, want %v", got.Timestamp, created)
	}
}

func TestConvertAMQPToBackendMessage_RemainingTTL(t *testing.T) {
	now := time.Unix(10_000, 0)

	// Header TTL as delivered.
	msg := amqp.NewMessage([]byte("x"))
	msg.Header = &amqp.MessageHeader{TTL: 45 * time.Second}
	if got := convertAMQPToBackendMessage(msg, false, now).TTL; got != 45000 {
		t.Errorf("header TTL: got %d ms, want 45000", got)
	}

	// An absolute expiry is authoritative and wins over the header.
	expiry := now.Add(20 * time.Second)
	msg.Properties = &amqp.MessageProperties{AbsoluteExpiryTime: &expiry}
	if got := convertAMQPToBackendMessage(msg, false, now).TTL; got != 20000 {
		t.Errorf("absolute expiry: got %d ms, want 20000", got)
	}

	// An expiry already in the past must not turn the message immortal (TTL 0
	// means "no expiry" when it is sent on).
	past := now.Add(-time.Second)
	msg.Properties = &amqp.MessageProperties{AbsoluteExpiryTime: &past}
	if got := convertAMQPToBackendMessage(msg, false, now).TTL; got != 1 {
		t.Errorf("expired: got %d ms, want 1", got)
	}

	// No TTL information at all.
	if got := convertAMQPToBackendMessage(amqp.NewMessage([]byte("x")), false, now).TTL; got != 0 {
		t.Errorf("no ttl: got %d, want 0", got)
	}
}

func TestBuildMessage_SubjectGroupIDCreationTime(t *testing.T) {
	created := time.UnixMilli(1_700_000_123_456)
	m := BuildMessage(MessageArgs{
		Payload: []byte("x"), Subject: "s", GroupID: "g", CreationTime: created,
	})
	if m.Properties == nil || m.Properties.Subject == nil || *m.Properties.Subject != "s" {
		t.Errorf("subject not set: %+v", m.Properties)
	}
	if m.Properties.GroupID == nil || *m.Properties.GroupID != "g" {
		t.Errorf("group-id not set: %+v", m.Properties)
	}
	if m.Properties.CreationTime == nil || !m.Properties.CreationTime.Equal(created) {
		t.Errorf("creation-time not set: %+v", m.Properties)
	}

	// Unset fields stay off the wire entirely.
	bare := BuildMessage(MessageArgs{Payload: []byte("x")})
	if bare.Properties != nil {
		t.Errorf("a message without metadata must carry no properties section, got %+v", bare.Properties)
	}
}
