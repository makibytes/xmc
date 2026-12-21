package cmd

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/makibytes/xmc/log"
)

func init() {
	// The "sh -c cat" targets below never confirm records; do not make every
	// test wait out the real hello timeout to learn that.
	bridgeHelloWait = 300 * time.Millisecond
}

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

// ---- confirmation protocol -------------------------------------------------

// confirmingTarget is a POSIX shell target that speaks the protocol: hello, then
// one confirmation per record, then (optionally) a tail of its own.
const confirmingTarget = `sh -c 'echo "#xmc-ack 0"; n=0; while IFS= read -r l; do n=$((n+1)); echo "#xmc-ack $n"; done' _`

func numberedMessages(n int) []*backends.Message {
	msgs := make([]*backends.Message, n)
	for i := range msgs {
		msgs[i] = &backends.Message{Data: []byte(fmt.Sprintf("m%d", i+1))}
	}
	return msgs
}

// runBridge executes `bridge src --to <target> <extra...>` and returns what the
// command printed on stdout and stderr, and its error.
func runBridge(t *testing.T, mock *mockQueueBackend, target string, extra ...string) (stdout, stderr string, err error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("command uses a POSIX shell")
	}
	cmd := NewBridgeCommand(mock, nil, true, true)
	cmd.SetArgs(append([]string{"src", "--to", target}, extra...))
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	err = cmd.Execute()
	return out.String(), errb.String(), err
}

func TestBridgeCommand_ConfirmingTargetNothingToHandBack(t *testing.T) {
	mock := &mockQueueBackend{receiveMsgs: numberedMessages(5)}
	out, errs, err := runBridge(t, mock, confirmingTarget, "-n", "5")
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, errs)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "#xmc-ack") {
			t.Errorf("confirmation line leaked into the output: %q", l)
		}
	}
	if !strings.Contains(out, "Forwarded 5 message(s)") {
		t.Errorf("summary missing or wrong:\n%s", out)
	}
	if strings.Contains(out, `"data"`) || strings.Contains(errs, "not confirmed") {
		t.Errorf("nothing should be handed back when everything was confirmed:\nout=%s\nerr=%s", out, errs)
	}
}

// The case that used to lose messages: the target takes the records into its
// pipe and then dies after storing only the first.
func TestBridgeCommand_UnconfirmedRecordsAreHandedBack(t *testing.T) {
	target := `sh -c 'echo "#xmc-ack 0"; IFS= read -r l; echo "#xmc-ack 1"; exit 3' _`
	mock := &mockQueueBackend{receiveMsgs: numberedMessages(5)}
	out, errs, err := runBridge(t, mock, target, "-n", "5")

	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("expected the target's exit status, got %v", err)
	}
	if !strings.Contains(err.Error(), "4 unconfirmed") {
		t.Errorf("error should count the handed-back records: %v", err)
	}
	if !strings.Contains(errs, "4 record(s)") {
		t.Errorf("stderr should explain the hand-back: %q", errs)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want 4 records handed back, got %d:\n%s", len(lines), out)
	}
	for i, l := range lines {
		rec, derr := decodeRecord([]byte(l))
		if derr != nil {
			t.Fatalf("hand-back line %d is not an NDJSON record: %v (%q)", i, derr, l)
		}
		if want := fmt.Sprintf("m%d", i+2); rec.Data != want {
			t.Errorf("record %d = %q, want %q (m1 was confirmed, the rest must come back in order)", i, rec.Data, want)
		}
	}
}

// A target that cannot even start (typo in the command, missing binary) is
// reported before a single message has been taken from the source.
func TestBridgeCommand_TargetThatCannotStartCostsNoMessage(t *testing.T) {
	mock := &mockQueueBackend{receiveMsgs: numberedMessages(3)}
	_, _, err := runBridge(t, mock, "xmc-no-such-binary-for-bridge-test", "-n", "3")
	if err == nil || !strings.Contains(err.Error(), "exit status 127") {
		t.Fatalf("expected the shell's 'command not found' status, got %v", err)
	}
	if mock.receiveCount != 0 {
		t.Errorf("%d message(s) were taken from the source although the target never started", mock.receiveCount)
	}
}

func TestBridgeCommand_NoAckSkipsTheHelloWait(t *testing.T) {
	prev := bridgeHelloWait
	bridgeHelloWait = time.Hour
	defer func() { bridgeHelloWait = prev }()

	mock := &mockQueueBackend{receiveMsgs: numberedMessages(2)}
	start := time.Now()
	out, _, err := runBridge(t, mock, "sh -c cat", "-n", "2", "--no-ack")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("--no-ack still waited for the hello")
	}
	if !strings.Contains(out, "Forwarded 2 message(s)") {
		t.Errorf("summary missing:\n%s", out)
	}
}

// The window: the bridge must stop reading when the target falls behind, and
// must not deadlock with records parked in its own batch buffer.
func TestBridgeCommand_WindowKeepsThePaceOfAConfirmingTarget(t *testing.T) {
	prev := bridgeWindowRecords
	bridgeWindowRecords = 2
	defer func() { bridgeWindowRecords = prev }()

	mock := &mockQueueBackend{receiveMsgs: numberedMessages(25)}
	out, errs, err := runBridge(t, mock, confirmingTarget, "-n", "25")
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, errs)
	}
	if !strings.Contains(out, "Forwarded 25 message(s)") {
		t.Errorf("summary missing or wrong:\n%s", out)
	}
	if strings.Contains(errs, "not confirmed") {
		t.Errorf("nothing should be handed back: %q", errs)
	}
}

// A target that says hello but never confirms (a filter that drops records, for
// one) must not hang the bridge: after the stall time it carries on unconfirmed.
func TestBridgeCommand_StalledConfirmationsDegradeInsteadOfHanging(t *testing.T) {
	prevW, prevS := bridgeWindowRecords, bridgeStallWait
	bridgeWindowRecords, bridgeStallWait = 3, 200*time.Millisecond
	defer func() { bridgeWindowRecords, bridgeStallWait = prevW, prevS }()
	var logged bytes.Buffer
	prevLog := log.SetErrorOutput(&logged)
	defer log.SetErrorOutput(prevLog)

	target := `sh -c 'echo "#xmc-ack 0"; cat >/dev/null' _`
	mock := &mockQueueBackend{receiveMsgs: numberedMessages(10)}
	out, _, err := runBridge(t, mock, target, "-n", "10")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "Forwarded 10 message(s)") {
		t.Errorf("summary missing or wrong:\n%s", out)
	}
	if strings.Contains(out, `"data"`) {
		t.Errorf("a target that exits cleanly gets nothing handed back:\n%s", out)
	}
	if !strings.Contains(logged.String(), "continuing without confirmations") {
		t.Errorf("the fallback should be announced, got %q", logged.String())
	}
}

// After a stall the bridge stops tracking, but what was still unconfirmed at
// that point, and what the target never took, must not vanish when it fails.
func TestBridgeCommand_FailureAfterStallHandsRecordsBack(t *testing.T) {
	for _, tc := range []struct {
		name, target, wantErr string
		want                  int
	}{
		{
			// takes everything into its pipe, then fails
			name:    "target exits non-zero",
			target:  `exec sh -c 'echo "#xmc-ack 0"; cat >/dev/null; exit 3' _`,
			wantErr: "exit status 3",
			want:    3, // the window that was unconfirmed at the stall
		},
		{
			// takes the first window, then closes its stdin
			name:    "write to target fails",
			target:  `exec sh -c 'echo "#xmc-ack 0"; head -n 3 >/dev/null; exec 0<&-; sleep 2' _`,
			wantErr: "write to target",
			want:    10,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("command uses a POSIX shell")
			}
			prevW, prevS := bridgeWindowRecords, bridgeStallWait
			bridgeWindowRecords, bridgeStallWait = 3, 500*time.Millisecond
			defer func() { bridgeWindowRecords, bridgeStallWait = prevW, prevS }()
			prevLog := log.SetErrorOutput(&bytes.Buffer{})
			defer log.SetErrorOutput(prevLog)

			mock := &mockQueueBackend{receiveMsgs: numberedMessages(10)}
			out, errs, err := runBridge(t, mock, tc.target, "-n", "10")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
			if msg := fmt.Sprintf("%d record(s) were printed", tc.want); !strings.Contains(err.Error(), msg) {
				t.Errorf("error should say %q: %v", msg, err)
			}
			if !strings.Contains(errs, "not confirmed") {
				t.Errorf("stderr should explain the hand-back: %q", errs)
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if len(lines) != tc.want {
				t.Fatalf("want %d records handed back, got %d:\n%s", tc.want, len(lines), out)
			}
			for i, l := range lines {
				rec, derr := decodeRecord([]byte(l))
				if derr != nil {
					t.Fatalf("hand-back line %d is not an NDJSON record: %v (%q)", i, derr, l)
				}
				if want := fmt.Sprintf("m%d", i+1); rec.Data != want {
					t.Errorf("record %d = %q, want %q", i, rec.Data, want)
				}
			}
		})
	}
}

func TestBridgeTarget_ConfirmationsRetireTrackedRecords(t *testing.T) {
	tgt := &bridgeTarget{hello: make(chan struct{}), progress: make(chan struct{}, 1)}
	tgt.onAck(0) // hello
	tgt.startAcking()
	for i := uint64(1); i <= 5; i++ {
		tgt.track(i, []byte(fmt.Sprintf("r%d\n", i)))
	}
	if got := len(tgt.unconfirmed()); got != 5 {
		t.Fatalf("5 tracked, %d unconfirmed", got)
	}
	tgt.onAck(2)
	if got := tgt.unconfirmed(); len(got) != 3 || string(got[0]) != "r3\n" {
		t.Fatalf("after ack 2 want r3..r5, got %q", got)
	}
	tgt.onAck(2) // a repeat or reordered line changes nothing
	tgt.onAck(1)
	if got := len(tgt.unconfirmed()); got != 3 {
		t.Fatalf("stale confirmations must be ignored, %d left", got)
	}
	tgt.onAck(5)
	if got := len(tgt.unconfirmed()); got != 0 || tgt.pendingBytes != 0 {
		t.Fatalf("all confirmed: %d pending, %d bytes", got, tgt.pendingBytes)
	}
}

func TestParseAckLine(t *testing.T) {
	cases := []struct {
		in   string
		n    uint64
		want bool
	}{
		{"#xmc-ack 0\n", 0, true},
		{"#xmc-ack 1234\n", 1234, true},
		{"#xmc-ack 7", 7, true},
		{"#xmc-ack x\n", 0, false},
		{"#xmc-ack\n", 0, false},
		{`{"data":"#xmc-ack 5"}` + "\n", 0, false},
		{"Forwarded 3 message(s)\n", 0, false},
	}
	for _, tc := range cases {
		if n, ok := parseAckLine([]byte(tc.in)); ok != tc.want || n != tc.n {
			t.Errorf("parseAckLine(%q) = %d, %v; want %d, %v", tc.in, n, ok, tc.n, tc.want)
		}
	}
}

// ---- the target side of the protocol ---------------------------------------

type refusingQueue struct {
	mockQueueBackend
	okSends int // sends that succeed before every further one fails
}

func (f *refusingQueue) Send(ctx context.Context, opts backends.SendOptions) error {
	if f.sendCount >= f.okSends {
		f.sendCount++
		return fmt.Errorf("broker rejected the message")
	}
	return f.mockQueueBackend.Send(ctx, opts)
}

func runSendNDJSON(t *testing.T, qb backends.QueueBackend, input string) (string, error) {
	t.Helper()
	cmd := NewSendCommand(qb, nil, nil, false)
	cmd.SetArgs([]string{"q", "--ndjson"})
	cmd.SetIn(strings.NewReader(input))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.Execute()
	return out.String(), err
}

func TestSendNDJSON_ConfirmsEachStoredRecordUnderABridge(t *testing.T) {
	t.Setenv(bridgeAckEnv, "1")
	out, err := runSendNDJSON(t, &mockQueueBackend{}, `{"data":"a"}`+"\n"+`{"data":"b"}`+"\n"+`{"data":"c"}`+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "#xmc-ack 0\n#xmc-ack 1\n#xmc-ack 2\n#xmc-ack 3\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

// A record the broker refused is not confirmed: exactly what the bridge needs
// to know to hand it back.
func TestSendNDJSON_DoesNotConfirmARecordTheBrokerRefused(t *testing.T) {
	t.Setenv(bridgeAckEnv, "1")
	out, err := runSendNDJSON(t, &refusingQueue{okSends: 1}, `{"data":"a"}`+"\n"+`{"data":"b"}`+"\n"+`{"data":"c"}`+"\n")
	if err == nil {
		t.Fatal("expected the send error")
	}
	if want := "#xmc-ack 0\n#xmc-ack 1\n"; out != want {
		t.Errorf("stdout = %q, want %q (record 2 was refused)", out, want)
	}
}

func TestSendNDJSON_SilentOutsideABridge(t *testing.T) {
	out, err := runSendNDJSON(t, &mockQueueBackend{}, `{"data":"a"}`+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if out != "" {
		t.Errorf("a plain --ndjson import must not print protocol lines, got %q", out)
	}
}
