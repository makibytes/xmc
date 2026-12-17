//go:build nats

package nats

import (
	"testing"

	natsclient "github.com/nats-io/nats.go"
)

func TestValidHeaderKey(t *testing.T) {
	for k, want := range map[string]bool{
		"env": true, "x-trace-id": true, "a.b": true, "Content_Type": true,
		"": false, "has space": false, "a:b": false, "tab\tkey": false, "ünï": false, "a/b": false, "q?": false,
	} {
		if got := validHeaderKey(k); got != want {
			t.Errorf("validHeaderKey(%q) = %v, want %v", k, got, want)
		}
	}
}

// The library's own check must agree with ours for every key we accept, or a
// relayed message still fails the whole publish.
func TestSetProperties_NeverProducesAnUnpublishableHeader(t *testing.T) {
	msg := natsclient.NewMsg("subj")
	setProperties(msg.Header, map[string]any{"env": "prod", "bad key": "x", "a:b": "y", "n": int64(1000000)})

	if msg.Header.Get("env") != "prod" || msg.Header.Get("n") != "1000000" {
		t.Errorf("valid properties lost: %v", msg.Header)
	}
	if len(msg.Header) != 2 {
		t.Errorf("invalid names must be skipped, got headers %v", msg.Header)
	}
}
