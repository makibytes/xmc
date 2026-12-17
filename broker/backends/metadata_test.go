package backends

import (
	"reflect"
	"testing"
	"time"
)

// notRelayed lists Message fields that deliberately do not become send
// options. A new Message field must either be wired into
// Message.SendOptions/PublishOptions or be added here with a reason.
var notRelayed = map[string]string{
	"InternalMetadata": "broker-specific display data, not portable across brokers",
}

// optionName maps a Message field to the name of its send-option counterpart.
func optionName(field string) string {
	if field == "Data" {
		return "Message"
	}
	return field
}

// fill sets v (a field of Message) to a recognisable non-zero value.
func fill(t *testing.T, name string, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString("x-" + name)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.Uint8 {
			t.Fatalf("field %s: unsupported slice type %s", name, v.Type())
		}
		v.SetBytes([]byte("payload"))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("k"), reflect.ValueOf("v"))
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(t, name, p.Elem())
		v.Set(p)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Unix(1_700_000_000, 0)))
			return
		}
		t.Fatalf("field %s: unsupported struct type %s", name, v.Type())
	default:
		t.Fatalf("field %s: unsupported kind %s — extend fill()", name, v.Kind())
	}
}

// TestMessageOptions_CopyEveryMetadataField is the guard against the relay
// commands drifting apart: it fills every Message field and requires the
// converted send/publish options to carry a non-zero counterpart.
func TestMessageOptions_CopyEveryMetadataField(t *testing.T) {
	msg := &Message{}
	mt := reflect.TypeOf(*msg)
	mv := reflect.ValueOf(msg).Elem()
	for i := 0; i < mt.NumField(); i++ {
		name := mt.Field(i).Name
		if _, skip := notRelayed[name]; skip {
			continue
		}
		fill(t, name, mv.Field(i))
	}

	cases := map[string]any{
		"SendOptions":    msg.SendOptions("q"),
		"PublishOptions": msg.PublishOptions("t"),
	}
	for typeName, opts := range cases {
		ov := reflect.ValueOf(opts)
		for i := 0; i < mt.NumField(); i++ {
			name := mt.Field(i).Name
			if _, skip := notRelayed[name]; skip {
				continue
			}
			f := ov.FieldByName(optionName(name))
			if !f.IsValid() {
				t.Errorf("%s has no field %q for Message.%s", typeName, optionName(name), name)
				continue
			}
			if f.IsZero() {
				t.Errorf("%s.%s is zero: Message.%s is not carried over", typeName, optionName(name), name)
			}
		}
	}

	// The destination is set, not copied from the message.
	if got := msg.SendOptions("dest").Queue; got != "dest" {
		t.Errorf("SendOptions.Queue = %q, want dest", got)
	}
	if got := msg.PublishOptions("dest").Topic; got != "dest" {
		t.Errorf("PublishOptions.Topic = %q, want dest", got)
	}
}

func TestMessageSendOptions_UnknownPriorityBecomesDefault(t *testing.T) {
	// A source without priority (nil) must not be relayed as priority 0, the
	// lowest real level.
	if got := (&Message{}).SendOptions("q").Priority; got != DefaultPriority {
		t.Errorf("nil priority relayed as %d, want default %d", got, DefaultPriority)
	}
	zero := 0
	if got := (&Message{Priority: &zero}).SendOptions("q").Priority; got != 0 {
		t.Errorf("explicit priority 0 relayed as %d, want 0", got)
	}
}

func TestRemainingTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		name     string
		deadline time.Time
		want     int64
	}{
		{"no deadline", time.Time{}, 0},
		{"30s left", now.Add(30 * time.Second), 30000},
		{"already past stays a short-lived message, never immortal", now.Add(-time.Second), 1},
		{"sub-millisecond left", now.Add(100 * time.Microsecond), 1},
	}
	for _, tc := range cases {
		if got := RemainingTTL(tc.deadline, now); got != tc.want {
			t.Errorf("%s: RemainingTTL = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAgedTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		name    string
		ttl     int64
		created time.Time
		want    int64
	}{
		{"no ttl stored", 0, now, 0},
		{"unknown age keeps stored ttl", 60000, time.Time{}, 60000},
		{"aged 10s", 60000, now.Add(-10 * time.Second), 50000},
		{"aged past ttl stays short-lived", 5000, now.Add(-time.Minute), 1},
	}
	for _, tc := range cases {
		if got := AgedTTL(tc.ttl, tc.created, now); got != tc.want {
			t.Errorf("%s: AgedTTL = %d, want %d", tc.name, got, tc.want)
		}
	}
}
