package cmd

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/spf13/cobra"
)

// fillMessage sets every relayable field of m to a distinct non-zero value.
// Fields of a kind it doesn't know make the test fail, so a new field forces
// whoever adds it to extend this helper and, through the round-trip test
// below, the NDJSON record.
func fillMessage(t *testing.T, m *backends.Message) {
	t.Helper()
	v := reflect.ValueOf(m).Elem()
	for i := 0; i < v.NumField(); i++ {
		name := v.Type().Field(i).Name
		f := v.Field(i)
		switch name {
		case "InternalMetadata":
			continue // not portable by design
		case "Data":
			f.SetBytes([]byte("payload"))
			continue
		case "Properties":
			f.Set(reflect.ValueOf(map[string]any{"env": "prod"}))
			continue
		case "Timestamp":
			f.Set(reflect.ValueOf(time.UnixMilli(1_700_000_123_456)))
			continue
		}
		switch f.Kind() {
		case reflect.String:
			f.SetString("x-" + name)
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int64:
			f.SetInt(12345)
		case reflect.Pointer:
			if f.Type().Elem().Kind() != reflect.Int {
				t.Fatalf("Message.%s: unsupported pointer type %s — extend fillMessage", name, f.Type())
			}
			p := reflect.New(f.Type().Elem())
			p.Elem().SetInt(7)
			f.Set(p)
		default:
			t.Fatalf("Message.%s: unsupported kind %s — extend fillMessage", name, f.Kind())
		}
	}
}

// TestMessageRecord_CarriesEveryMessageField is the NDJSON half of the
// metadata guard (the other half is backends.TestMessageOptions_CopyEveryMetadataField):
// whatever a source adapter puts into a Message must survive export, JSON and
// import unchanged, or `bridge` silently loses it.
func TestMessageRecord_CarriesEveryMessageField(t *testing.T) {
	var orig backends.Message
	fillMessage(t, &orig)

	line, err := json.Marshal(newMessageRecord(&orig, true))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := decodeRecord(line)
	if err != nil {
		t.Fatal(err)
	}
	got, err := rec.message()
	if err != nil {
		t.Fatal(err)
	}
	got.InternalMetadata = nil
	if !reflect.DeepEqual(&orig, got) {
		t.Errorf("record round trip lost metadata:\n sent %+v\n got  %+v", orig, *got)
	}
}

func TestMessageRecord_PriorityZeroIsNotUnknown(t *testing.T) {
	// A source without priority (nil) must not appear in the record at all...
	line, _ := json.Marshal(newMessageRecord(&backends.Message{Data: []byte("a")}, true))
	if strings.Contains(string(line), "priority") {
		t.Errorf("unknown priority must be omitted, got %s", line)
	}
	// ...while a real priority 0 (the lowest level) must be kept.
	zero := 0
	line, _ = json.Marshal(newMessageRecord(&backends.Message{Data: []byte("a"), Priority: &zero}, true))
	if !strings.Contains(string(line), `"priority":0`) {
		t.Errorf("explicit priority 0 must be kept, got %s", line)
	}
}

// Kafka/Pulsar/NATS/... report no priority. Importing their records into an
// AMQP broker used to send priority 0, the lowest level, instead of the
// default 4 a plain `send` uses.
func TestSendCommand_NDJSONImport_UnknownPriorityGetsDefault(t *testing.T) {
	withStdin(t, `{"data":"x"}`+"\n", func() {
		mock := &mockQueueBackend{}
		cmd := NewSendCommand(mock, nil, nil)
		cmd.SetArgs([]string{"q", "--ndjson"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if mock.lastSendOpts.Priority != backends.DefaultPriority {
			t.Errorf("priority = %d, want default %d", mock.lastSendOpts.Priority, backends.DefaultPriority)
		}
	})
	withStdin(t, `{"data":"x","priority":0}`+"\n", func() {
		mock := &mockQueueBackend{}
		cmd := NewSendCommand(mock, nil, nil)
		cmd.SetArgs([]string{"q", "--ndjson"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if mock.lastSendOpts.Priority != 0 {
			t.Errorf("explicit priority 0 became %d", mock.lastSendOpts.Priority)
		}
	})
}

func TestSendCommand_NDJSONImport_RelaysTTLSubjectTimestamp(t *testing.T) {
	in := `{"data":"x","ttlMs":30000,"subject":"orders","timestampMs":1700000123456}` + "\n"
	withStdin(t, in, func() {
		mock := &mockQueueBackend{}
		cmd := NewSendCommand(mock, nil, nil)
		cmd.SetArgs([]string{"q", "--ndjson"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		o := mock.lastSendOpts
		if o.TTL != 30000 || o.Subject != "orders" || o.Timestamp.UnixMilli() != 1700000123456 {
			t.Errorf("ttl/subject/timestamp not relayed: %+v", o)
		}
	})
}

// The target-side flags used to be silently ignored for --ndjson input
// (except -K and -E): `bridge --to 'amc send q -d -P env=prod'` dropped both.
func TestSendCommand_NDJSONImport_AppliesTargetFlags(t *testing.T) {
	withStdin(t, `{"data":"b"}`+"\n", func() {
		mock := &mockQueueBackend{}
		extra := func(*cobra.Command) map[string]string { return map[string]string{"qos": "1"} }
		cmd := NewSendCommand(mock, nil, extra)
		cmd.SetArgs([]string{"q", "--ndjson", "-d", "-Y", "9", "--subject", "s", "-P", "env=prod"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		o := mock.lastSendOpts
		if !o.Persistent || o.Priority != 9 || o.Subject != "s" || o.Properties["env"] != "prod" {
			t.Errorf("target flags ignored for --ndjson: %+v", o)
		}
		if o.Extra["qos"] != "1" {
			t.Errorf("broker-specific flags (--qos, --fifo, ...) ignored for --ndjson: %v", o.Extra)
		}
	})
}

func TestRecordSendOptions_MergeRules(t *testing.T) {
	pf := produceFlags{
		contentType: "application/json", correlationID: "corr", replyTo: "rq", subject: "s",
		priority: 9, persistent: true, ttl: 60000, key: "fk",
		properties: map[string]any{"env": "flag", "extra": "1"},
	}
	pf.set.contentType, pf.set.correlationID, pf.set.replyTo = true, true, true
	pf.set.subject, pf.set.priority = true, true
	extra := map[string]string{"qos": "1"}

	// Record carries its own values: they win, flags only add.
	two := 2
	full := messageRecord{Data: "a", Priority: &two, ContentType: "text/x", Key: "rk", TTLMs: 5000,
		Properties: map[string]any{"env": "rec", "n": int64(1)}}
	o, err := pf.recordSendOptions("q", full, extra)
	if err != nil {
		t.Fatal(err)
	}
	if o.Priority != 2 || o.ContentType != "text/x" || o.Key != "rk" || o.TTL != 5000 {
		t.Errorf("record values must win: %+v", o)
	}
	if o.CorrelationID != "corr" || o.ReplyTo != "rq" || o.Subject != "s" || !o.Persistent {
		t.Errorf("flags must fill the gaps: %+v", o)
	}
	if o.Properties["env"] != "rec" || o.Properties["extra"] != "1" || o.Properties["n"] != int64(1) {
		t.Errorf("properties must merge with the record on top: %v", o.Properties)
	}
	if o.Extra["qos"] != "1" {
		t.Errorf("broker-specific flags must reach the adapter: %v", o.Extra)
	}

	// Bare record: every explicit flag applies.
	o, _ = pf.recordSendOptions("q", messageRecord{Data: "b"}, nil)
	if o.Priority != 9 || o.ContentType != "application/json" || o.Key != "fk" || o.TTL != 60000 {
		t.Errorf("flags must apply to a bare record: %+v", o)
	}

	// Flags that were not passed explicitly must not invent metadata: their
	// defaults (-Y 4, -T text/plain) would otherwise stamp every record.
	def := produceFlags{contentType: "text/plain", priority: 4}
	o, _ = def.recordSendOptions("q", messageRecord{Data: "c"}, nil)
	if o.ContentType != "" {
		t.Errorf("default content-type must not be invented, got %q", o.ContentType)
	}
	if o.Priority != backends.DefaultPriority {
		t.Errorf("priority = %d, want default", o.Priority)
	}
	if o.MessageID != "" {
		t.Errorf("one -I for a whole batch would duplicate every message, got %q", o.MessageID)
	}
}

func TestDecodeRecord_KeepsIntegersIntegral(t *testing.T) {
	rec, err := decodeRecord([]byte(`{"data":"x","properties":{"big":1000000,"neg":-5,"f":1.5,"huge":18446744073709551615,"nested":{"n":7},"list":[1,2.5],"s":"1000000","b":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	p := rec.Properties
	if p["big"] != int64(1000000) || p["neg"] != int64(-5) || p["f"] != 1.5 || p["huge"] != uint64(18446744073709551615) {
		t.Errorf("numbers not normalised: %#v", p)
	}
	if p["nested"].(map[string]any)["n"] != int64(7) {
		t.Errorf("nested number not normalised: %#v", p["nested"])
	}
	if l := p["list"].([]any); l[0] != int64(1) || l[1] != 2.5 {
		t.Errorf("list numbers not normalised: %#v", l)
	}
	if p["s"] != "1000000" || p["b"] != true {
		t.Errorf("non-numbers must be untouched: %#v", p)
	}
	// The reason this matters: header brokers stringify with %v, which turns a
	// float64 1000000 into "1e+06".
	if got := backends.StringifyProps(p)["big"]; got != "1000000" {
		t.Errorf("stringified integer property = %q, want 1000000", got)
	}
}

func TestDecodeRecord_RejectsTrailingData(t *testing.T) {
	if _, err := decodeRecord([]byte(`{"data":"a"} {"data":"b"}`)); err == nil {
		t.Error("two records on one line must be an error, like json.Unmarshal reported")
	}
}
