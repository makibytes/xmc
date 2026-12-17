//go:build azure

package azuresb

import (
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
)

func TestToSBMessage_Subject(t *testing.T) {
	m := toSBMessage([]byte("x"), nil, "", "", "", "", "orders", 0)
	if m.Subject == nil || *m.Subject != "orders" {
		t.Errorf("Subject = %v, want orders", m.Subject)
	}
	if bare := toSBMessage([]byte("x"), nil, "", "", "", "", "", 0); bare.Subject != nil {
		t.Errorf("an unset subject must stay off the wire, got %q", *bare.Subject)
	}
}

func TestSBToBackendMessage_SubjectTimestampTTL(t *testing.T) {
	now := time.Unix(10_000, 0)
	subject := "orders"
	enq := now.Add(-10 * time.Second)
	ttl := 60 * time.Second
	expires := enq.Add(ttl)
	seq := int64(7)

	got := sbToBackendMessageAt(&azservicebus.ReceivedMessage{
		Body: []byte("x"), Subject: &subject, EnqueuedTime: &enq, TimeToLive: &ttl,
		ExpiresAt: &expires, SequenceNumber: &seq,
	}, now)

	if got.Subject != subject {
		t.Errorf("Subject = %q, want %q", got.Subject, subject)
	}
	if !got.Timestamp.Equal(enq) {
		t.Errorf("Timestamp = %v, want enqueued time %v", got.Timestamp, enq)
	}
	// 60s TTL, enqueued 10s ago: 50s are left, which is what a relay must carry.
	if got.TTL != 50000 {
		t.Errorf("TTL = %d ms, want 50000 (remaining, not the original 60000)", got.TTL)
	}
}

func TestSBToBackendMessage_NeverExpiringIsNoTTL(t *testing.T) {
	now := time.Unix(10_000, 0)
	enq := now
	forever := time.Duration(1<<63 - 1) // Service Bus default for "no expiry"
	got := sbToBackendMessageAt(&azservicebus.ReceivedMessage{
		Body: []byte("x"), EnqueuedTime: &enq, TimeToLive: &forever,
	}, now)
	if got.TTL != 0 {
		t.Errorf("TTL = %d, want 0: the default TimeToLive is not a deadline to relay", got.TTL)
	}
}
