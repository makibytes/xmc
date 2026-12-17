//go:build mqtt

package mqtt

import (
	"testing"

	"github.com/eclipse/paho.golang/paho"
)

func TestConvertPublish_MessageExpiryBecomesTTL(t *testing.T) {
	expiry := uint32(90)
	got := convertPublish(&paho.Publish{
		Payload:    []byte("x"),
		Properties: &paho.PublishProperties{MessageExpiry: &expiry},
	}, false)
	if got.TTL != 90000 {
		t.Errorf("TTL = %d ms, want 90000", got.TTL)
	}
}

func TestBuildPublishProperties_TTLRoundTrip(t *testing.T) {
	p := buildPublishProperties(nil, "", "", "", "", 1500)
	if p == nil || p.MessageExpiry == nil || *p.MessageExpiry != 2 {
		t.Fatalf("1500 ms must round up to 2 s, got %+v", p)
	}
	got := convertPublish(&paho.Publish{Payload: []byte("x"), Properties: p}, false)
	if got.TTL != 2000 {
		t.Errorf("relayed TTL = %d ms, want 2000", got.TTL)
	}
}

func TestConvertPublish_NoExpiryMeansNoTTL(t *testing.T) {
	got := convertPublish(&paho.Publish{Payload: []byte("x"), Properties: &paho.PublishProperties{}}, false)
	if got.TTL != 0 {
		t.Errorf("TTL = %d, want 0", got.TTL)
	}
}
