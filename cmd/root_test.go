package cmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/makibytes/xmc/log"
	"github.com/spf13/cobra"
)

func TestWarnUnsupportedFlags(t *testing.T) {
	var buf bytes.Buffer
	prev := log.SetErrorOutput(&buf)
	defer log.SetErrorOutput(prev)

	c := &cobra.Command{Use: "send"}
	c.Flags().Int("priority", 4, "")
	c.Flags().Bool("persistent", false, "")
	c.Flags().String("subject", "", "")
	c.Flags().String("key", "", "")
	c.Flags().String("selector", "", "")
	for flag, val := range map[string]string{"priority": "9", "subject": "s", "key": "k", "selector": "a=b"} {
		if err := c.Flags().Set(flag, val); err != nil {
			t.Fatal(err)
		}
	}

	// A Kafka-like broker: stores a key, nothing else of the five.
	warnUnsupportedFlags(c, backends.CapsKafka)

	out := buf.String()
	for _, want := range []string{"--priority", "--subject", "--selector"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected a note about %s, got %q", want, out)
		}
	}
	// key is stored by Kafka; persistent was registered but not set.
	for _, unwanted := range []string{"--key", "--persistent"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("unexpected note for %s: %q", unwanted, out)
		}
	}
}

func TestWarnUnsupportedFlags_KeyDependsOnQueueVersusTopic(t *testing.T) {
	// RabbitMQ reads a key as the routing key on publish, but sends nothing for
	// it to a queue.
	for verb, wantNote := range map[string]bool{"send": true, "publish": false} {
		var buf bytes.Buffer
		prev := log.SetErrorOutput(&buf)
		c := &cobra.Command{Use: verb}
		c.Flags().String("key", "", "")
		_ = c.Flags().Set("key", "rk")
		warnUnsupportedFlags(c, backends.CapsRabbitMQ)
		log.SetErrorOutput(prev)
		if got := strings.Contains(buf.String(), "--key"); got != wantNote {
			t.Errorf("%s: note for --key = %v, want %v (%q)", verb, got, wantNote, buf.String())
		}
	}
}

func TestDropNotifier_ReportsEachDroppedFieldOnce(t *testing.T) {
	var buf bytes.Buffer
	prev := log.SetErrorOutput(&buf)
	defer log.SetErrorOutput(prev)

	n := newDropNotifier(withCapabilities(context.Background(), backends.CapsKafka), false)
	// Kafka stores ttl and key: priority and subject are what a record from
	// Artemis would lose. persistent and timestamp are advisory.
	used := backends.FieldPriority | backends.FieldSubject | backends.FieldTTL | backends.FieldKey | backends.FieldPersistent | backends.FieldTimestamp
	n.note(used)
	n.note(used) // the next record: nothing new to say
	n.note(backends.FieldPriority)

	out := buf.String()
	if strings.Count(out, "note:") != 1 {
		t.Fatalf("want exactly one note, got %q", out)
	}
	if !strings.Contains(out, "priority, subject") {
		t.Errorf("note should name priority and subject: %q", out)
	}
	for _, unwanted := range []string{"ttl", "key", "persistent", "timestamp"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("note mentions %s although it is stored or advisory: %q", unwanted, out)
		}
	}
}

func TestDropNotifier_SilentWithoutDeclaration(t *testing.T) {
	var buf bytes.Buffer
	prev := log.SetErrorOutput(&buf)
	defer log.SetErrorOutput(prev)

	newDropNotifier(context.Background(), false).note(backends.FieldPriority)
	if buf.Len() != 0 {
		t.Errorf("undeclared capabilities must not produce notes, got %q", buf.String())
	}
}

// End to end through the real command: Artemis-shaped records into a
// Kafka-shaped target.
func TestSendNDJSON_NotesWhatTheTargetDrops(t *testing.T) {
	var buf bytes.Buffer
	prev := log.SetErrorOutput(&buf)
	defer log.SetErrorOutput(prev)

	spec, _ := newTestRoot(&mockQueueBackend{}, &mockTopicBackend{})
	spec.Capabilities = &backends.CapsKafka
	root := NewRootCommand(spec)
	root.SetIn(strings.NewReader(
		`{"data":"a","priority":7,"subject":"s","ttlMs":1000}` + "\n" +
			`{"data":"b","priority":2,"subject":"t"}` + "\n"))
	root.SetArgs([]string{"send", "q", "--ndjson"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(buf.String(), "does not store priority, subject"); got != 1 {
		t.Errorf("want one note naming priority and subject, got %d in %q", got, buf.String())
	}
}
