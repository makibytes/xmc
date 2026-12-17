package cmd

import (
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/makibytes/xmc/broker/backends"
)

// The target subprocess is real (bridge spawns it via the shell), so tests use
// "sh -c cat" as a target that tolerates the auto-appended --ndjson (an inner
// shell absorbs it as an ignored positional arg) and simply echoes stdin to
// stdout, letting us assert on the streamed NDJSON.

func TestBridgeCommand_QueueSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	msgs := []*backends.Message{{Data: []byte("a")}, {Data: []byte("b")}}
	mock := &mockQueueBackend{receiveMsgs: msgs}
	cmd := NewBridgeCommand(mock, nil, true, true)
	// -n caps the loop at exactly len(msgs): bridge (unlike forward) has no
	// special-case for a terminal error, so a scripted receiveErr would
	// surface as a command failure instead of a clean stop.
	cmd.SetArgs([]string{"src", "--to", "sh -c cat", "-n", "2"})

	out := captureStdout(t, func() {
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	if mock.receiveCount == 0 {
		t.Error("expected Receive to be called for a queue source")
	}
	if !strings.Contains(out, `"data":"a"`) || !strings.Contains(out, `"data":"b"`) {
		t.Errorf("expected bridged NDJSON payloads in output, got %q", out)
	}
}

func TestBridgeCommand_TopicSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	msgs := []*backends.Message{{Data: []byte("e1")}}
	mock := &mockTopicBackend{subscribeMsgs: msgs}
	// queueBackend is nil: a plain NewBridgeCommand caller must pass exactly
	// one of queueBackend/topicBackend (WrapBridgeCommand and the shell's
	// pipeline builder both enforce this at the call site).
	cmd := NewBridgeCommand(nil, mock, true, true)
	cmd.SetArgs([]string{"src", "--to", "sh -c cat", "-n", "1"})

	out := captureStdout(t, func() {
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
	if mock.subscribeCount == 0 {
		t.Error("expected Subscribe to be called for a topic source")
	}
	if !strings.Contains(out, `"data":"e1"`) {
		t.Errorf("expected bridged NDJSON payload in output, got %q", out)
	}
}

func TestBridgeCommand_FlagPresence(t *testing.T) {
	dual := NewBridgeCommand(nil, nil, true, true)
	if dual.Flags().Lookup("topic") == nil {
		t.Error("expected --topic flag on a dual-capable broker")
	}
	if dual.Flags().Lookup("group") == nil {
		t.Error("expected --group flag when topic-capable")
	}

	queueOnly := NewBridgeCommand(nil, nil, true, false)
	if queueOnly.Flags().Lookup("topic") != nil {
		t.Error("did not expect --topic flag on a queue-only broker")
	}
	if queueOnly.Flags().Lookup("group") != nil {
		t.Error("did not expect --group flag on a queue-only broker")
	}

	topicOnly := NewBridgeCommand(nil, nil, false, true)
	if topicOnly.Flags().Lookup("topic") != nil {
		t.Error("did not expect --topic flag on a topic-only broker (topology is forced)")
	}
	if topicOnly.Flags().Lookup("group") == nil {
		t.Error("expected --group flag on a topic-only broker")
	}
}

func TestResolveBridgeTopology(t *testing.T) {
	// Single-capability brokers force their sole topology regardless of flags.
	if got := resolveBridgeTopology(NewBridgeCommand(nil, nil, true, false), true, false); got {
		t.Error("queue-only broker should force useTopic = false")
	}
	if got := resolveBridgeTopology(NewBridgeCommand(nil, nil, false, true), false, true); !got {
		t.Error("topic-only broker should force useTopic = true")
	}

	// Dual broker reads the --topic flag.
	dual := NewBridgeCommand(nil, nil, true, true)
	if err := dual.ParseFlags([]string{"src", "--to", "x", "--topic"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	if got := resolveBridgeTopology(dual, true, true); !got {
		t.Error("dual broker with --topic should resolve useTopic = true")
	}
}

// A target that fails must fail the bridge. It used to exit 0 and print
// "Forwarded N message(s)" regardless of what the target did.
func TestBridgeCommand_TargetExitStatusIsReported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	msgs := []*backends.Message{{Data: []byte("a")}, {Data: []byte("b")}}
	mock := &mockQueueBackend{receiveMsgs: msgs}
	cmd := NewBridgeCommand(mock, nil, true, true)
	cmd.SetArgs([]string{"src", "--to", "sh -c 'cat >/dev/null; exit 3'", "-n", "2"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true

	var err error
	captureStdout(t, func() { err = cmd.Execute() })
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("expected the target's exit status in the error, got %v", err)
	}
}

// A target that dies right away is detected without waiting for a write to fail.
func TestBridgeCommand_TargetThatDiesImmediatelyFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	msgs := make([]*backends.Message, 50)
	for i := range msgs {
		msgs[i] = &backends.Message{Data: []byte("x")}
	}
	mock := &mockQueueBackend{receiveMsgs: msgs, receiveErr: backends.ErrNoMessageAvailable}
	cmd := NewBridgeCommand(mock, nil, true, true)
	cmd.SetArgs([]string{"src", "--to", "sh -c 'exit 4'", "-n", "50"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true

	var err error
	captureStdout(t, func() { err = cmd.Execute() })
	if err == nil || !strings.Contains(err.Error(), "exit status 4") {
		t.Fatalf("expected the target's exit status in the error, got %v", err)
	}
}

func TestBridgeCommand_RequestsPropertiesFromTheSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	mock := &mockQueueBackend{receiveMsgs: []*backends.Message{{Data: []byte("a")}}}
	cmd := NewBridgeCommand(mock, nil, true, true)
	cmd.SetArgs([]string{"src", "--to", "sh -c cat", "-n", "1"})
	captureStdout(t, func() { _ = cmd.Execute() })
	// The zero value is VerbosityQuiet ("data only"), which a relay must not use.
	if mock.lastReceiveOpts.Verbosity < backends.VerbosityNormal {
		t.Errorf("bridge reads with verbosity %v, want at least Normal", mock.lastReceiveOpts.Verbosity)
	}
}

// End to end through the real NDJSON wire format: everything the source adapter
// reported must come out the other end of the pipe unchanged.
func TestBridgeCommand_RelaysEveryMetadataField(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	var orig backends.Message
	fillMessage(t, &orig)
	mock := &mockQueueBackend{receiveMsgs: []*backends.Message{&orig}}
	cmd := NewBridgeCommand(mock, nil, true, true)
	cmd.SetArgs([]string{"src", "--to", "sh -c cat", "-n", "1"})

	out := captureStdout(t, func() {
		if err := cmd.Execute(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	line, _, _ := strings.Cut(out, "\n")
	rec, err := decodeRecord([]byte(line))
	if err != nil {
		t.Fatalf("bridge output is not an NDJSON record: %v (%q)", err, line)
	}
	got, err := rec.message()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&orig, got) {
		t.Errorf("metadata changed in transit:\n sent %+v\n got  %+v", orig, *got)
	}
}

func TestRecoverUndelivered(t *testing.T) {
	data := []byte(`{"data":"a"}` + "\n" + `{"data":"b"}` + "\n" + `{"data":"c"}` + "\n")
	first := len(`{"data":"a"}` + "\n")

	t.Run("nothing accepted: everything is recovered", func(t *testing.T) {
		var out, errw strings.Builder
		if n := recoverUndelivered(&out, &errw, data, 0); n != 3 || out.String() != string(data) {
			t.Errorf("n=%d out=%q", n, out.String())
		}
		if !strings.Contains(errw.String(), "send --ndjson") {
			t.Errorf("operator hint missing: %q", errw.String())
		}
	})
	t.Run("whole records accepted are not repeated", func(t *testing.T) {
		var out, errw strings.Builder
		if n := recoverUndelivered(&out, &errw, data, first); n != 2 || out.String() != string(data[first:]) {
			t.Errorf("n=%d out=%q", n, out.String())
		}
	})
	t.Run("a half-written record is recovered whole", func(t *testing.T) {
		var out, errw strings.Builder
		n := recoverUndelivered(&out, &errw, data, first+5) // cut inside record b
		if n != 2 || out.String() != string(data[first:]) {
			t.Errorf("n=%d out=%q", n, out.String())
		}
	})
}
