package amqpcommon

import (
	"testing"
	"time"

	"github.com/Azure/go-amqp"

	"github.com/makibytes/xmc/broker/backends"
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

func TestIDString(t *testing.T) {
	uuid := amqp.UUID{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0}
	cases := []struct {
		name string
		id   any
		want string
	}{
		{"nil", nil, ""},
		{"string", "ID:abc-1", "ID:abc-1"},
		{"ulong", uint64(18446744073709551615), "18446744073709551615"},
		{"uuid", uuid, "12345678-9abc-def0-1234-56789abcdef0"},
		{"printable binary stays text", []byte("order-42"), "order-42"},
		{"binary becomes hex", []byte{0x0c, 0x22, 0xff}, "0c22ff"},
		{"binary with a NUL byte", []byte("a\x00b"), "610062"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IDString(tc.id); got != tc.want {
				t.Errorf("IDString(%#v) = %q, want %q", tc.id, got, tc.want)
			}
		})
	}
}

func TestConvertAMQPToBackendMessage_BinaryIDs(t *testing.T) {
	msg := amqp.NewMessage([]byte("x"))
	msg.Properties = &amqp.MessageProperties{
		MessageID:     []byte{0xde, 0xad, 0xbe, 0xef},
		CorrelationID: amqp.UUID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
	}
	got := ConvertAMQPToBackendMessage(msg, true)
	if got.MessageID != "deadbeef" {
		t.Errorf("MessageID = %q, want deadbeef", got.MessageID)
	}
	if got.CorrelationID != "01020304-0506-0708-090a-0b0c0d0e0f10" {
		t.Errorf("CorrelationID = %q", got.CorrelationID)
	}
}

func TestBuildMessage_AbsoluteExpiry(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	t.Run("a TTL is sent as header TTL and absolute expiry", func(t *testing.T) {
		m := buildMessageAt(MessageArgs{Payload: []byte("x"), TTL: 300000}, t0)
		if m.Header.TTL != 5*time.Minute {
			t.Errorf("header TTL = %v, want 5m", m.Header.TTL)
		}
		if m.Properties == nil || m.Properties.AbsoluteExpiryTime == nil {
			t.Fatal("absolute-expiry-time not set")
		}
		if got, want := *m.Properties.AbsoluteExpiryTime, t0.Add(5*time.Minute); !got.Equal(want) {
			t.Errorf("absolute-expiry-time = %v, want %v", got, want)
		}
	})

	t.Run("NoAbsoluteExpiry sends the header TTL alone", func(t *testing.T) {
		m := buildMessageAt(MessageArgs{Payload: []byte("x"), TTL: 300000, NoAbsoluteExpiry: true}, t0)
		if m.Header.TTL != 5*time.Minute {
			t.Errorf("header TTL = %v, want 5m", m.Header.TTL)
		}
		if m.Properties != nil {
			t.Errorf("properties section should be omitted, got %+v", m.Properties)
		}
	})

	t.Run("no TTL, no expiry on the wire", func(t *testing.T) {
		m := buildMessageAt(MessageArgs{Payload: []byte("x")}, t0)
		if m.Properties != nil || m.Header.TTL != 0 {
			t.Errorf("unexpected expiry: header=%+v props=%+v", m.Header, m.Properties)
		}
	})

	t.Run("a reader sees the true remainder after the message waited", func(t *testing.T) {
		m := buildMessageAt(MessageArgs{Payload: []byte("x"), TTL: 300000}, t0)
		// The brokers leave both fields untouched; 20 s later a relay reads it.
		got := convertAMQPToBackendMessage(m, false, t0.Add(20*time.Second))
		if got.TTL != 280000 {
			t.Errorf("TTL = %d ms, want 280000 (header alone would say 300000)", got.TTL)
		}
	})
}

// Artemis reports every optional field an AMQP message can carry (see
// backends.CapsArtemis); and what BuildMessage stores, ConvertAMQPToBackendMessage
// reports, so a relay between AMQP brokers loses nothing.
func TestAMQP_StoresAndReportsDeclaredCapabilities(t *testing.T) {
	msg := BuildMessage(MessageArgs{
		Payload: []byte("x"), Subject: "s", GroupID: "g", CreationTime: time.Now(),
		Priority: 7, Durable: true, TTL: 60000,
	})
	got := backends.PopulatedFields(ConvertAMQPToBackendMessage(msg, false))
	if got != backends.CapsArtemis.Reports {
		t.Errorf("AMQP reports %q, CapsArtemis.Reports declares %q", got, backends.CapsArtemis.Reports)
	}
	if backends.CapsArtemis.Stores != backends.CapsArtemis.Reports {
		t.Errorf("Artemis stores %q but reports %q", backends.CapsArtemis.Stores, backends.CapsArtemis.Reports)
	}
}
