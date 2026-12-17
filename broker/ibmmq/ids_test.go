package ibmmq

import (
	"encoding/hex"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMQIDToStringPrintable(t *testing.T) {
	id := make([]byte, 24)
	copy(id, "my-correlation-id")
	if got := mqIDToString(id); got != "my-correlation-id" {
		t.Errorf("printable ID = %q, want %q", got, "my-correlation-id")
	}
}

func TestMQIDToStringEmpty(t *testing.T) {
	if got := mqIDToString(make([]byte, 24)); got != "" {
		t.Errorf("all-NUL ID = %q, want empty", got)
	}
}

func TestMQIDToStringBinary(t *testing.T) {
	// Broker-generated style: "AMQ " + queue manager name + binary suffix.
	id := make([]byte, 24)
	copy(id, "AMQ QM1 ")
	id[8], id[9], id[10] = 0x01, 0xfe, 0x99
	got := mqIDToString(id)
	want := hex.EncodeToString(id)
	if got != want {
		t.Errorf("binary ID = %q, want full hex %q", got, want)
	}
	if strings.ContainsAny(got, "\x00\x01") {
		t.Error("binary ID output must not contain raw control bytes")
	}
}

func TestFitMQID(t *testing.T) {
	short := "order-42"
	if got, cut := fitMQID(short); got != short || cut {
		t.Errorf("short ID changed: %q %v", got, cut)
	}
	exact := strings.Repeat("a", 24)
	if got, cut := fitMQID(exact); got != exact || cut {
		t.Errorf("24-byte ID changed: %q %v", got, cut)
	}
	uuid := "3f8e2a64-9d1c-4b7e-8a52-0c6d1f4e9b37" // 36 chars
	got, cut := fitMQID(uuid)
	if !cut || got != uuid[:24] {
		t.Errorf("uuid: got %q cut=%v, want first 24 bytes", got, cut)
	}
	// Never split a multi-byte rune: 23 ASCII bytes + a 2-byte rune straddles the limit.
	straddle := strings.Repeat("a", 23) + "é" + "tail"
	got, cut = fitMQID(straddle)
	if !cut || len(got) > mqIDLen || !utf8.ValidString(got) {
		t.Errorf("straddling rune: got %q (%d bytes) valid=%v", got, len(got), utf8.ValidString(got))
	}
}

func TestFullMQID(t *testing.T) {
	uuid := "3f8e2a64-9d1c-4b7e-8a52-0c6d1f4e9b37"
	native, _ := fitMQID(uuid)

	if got, ok := fullMQID(native, uuid); !ok || got != uuid {
		t.Errorf("genuine spill: got %q ok=%v, want the full ID", got, ok)
	}
	// A user property that merely shares the reserved name must stay a property.
	if _, ok := fullMQID(native, "something-else-entirely-that-is-long"); ok {
		t.Error("a property that is not the source of the MQMD field must not replace the ID")
	}
	if _, ok := fullMQID("", "short"); ok {
		t.Error("a short property is not a spilled ID")
	}
}
