//go:build redis

package redis

import (
	"testing"
	"time"
)

func TestRedisFields_KeyRoundTripAndTimestamp(t *testing.T) {
	fields := buildFields([]byte("x"), map[string]any{"key": "user-prop"}, "m1", "", "", "", "partition-key")
	msg := streamToMessage("1700000123456-0", fields)

	if msg.Key != "partition-key" {
		t.Errorf("Key = %q, want partition-key", msg.Key)
	}
	// A user property that happens to be called "key" must not collide with the
	// message key: properties live under the p: prefix.
	if msg.Properties["key"] != "user-prop" {
		t.Errorf("user property key = %v, want user-prop", msg.Properties["key"])
	}
	if want := time.UnixMilli(1700000123456); !msg.Timestamp.Equal(want) {
		t.Errorf("Timestamp = %v, want %v (entry ID time)", msg.Timestamp, want)
	}
}

func TestRedisFields_NoKeyNoField(t *testing.T) {
	if _, ok := buildFields([]byte("x"), nil, "", "", "", "", "")["key"]; ok {
		t.Error("an empty key must not be stored")
	}
}

func TestEntryIDTime_Garbage(t *testing.T) {
	for _, id := range []string{"", "abc", "-1-0", "0-1"} {
		if got := entryIDTime(id); !got.IsZero() {
			t.Errorf("entryIDTime(%q) = %v, want zero", id, got)
		}
	}
}
