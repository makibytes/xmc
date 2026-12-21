package cmd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/makibytes/xmc/log"
	"github.com/spf13/cobra"
)

// NewBridgeCommand creates the bridge command: reads from a source and streams
// the messages as NDJSON to an external command's stdin (cross-broker relay).
//
// The source defaults to a queue. On a broker that also supports topics,
// --topic reads the source as a topic (subscribe) instead. The target's
// topology is chosen freely by the caller through the --to command itself
// (e.g. "... send q" for a queue, "... publish t" for a topic), so bridge
// already supports queue->topic and topic->queue relays; --topic only
// disambiguates the *source* side. queueBackend/topicBackend may be nil — only
// the one actually needed for the resolved source topology is used;
// queueCapable/topicCapable reflect what the broker supports at all (used to
// decide which flags to register) and may differ from backend-nilness when
// this is called for flag-registration only (see WrapBridgeCommand).
func NewBridgeCommand(queueBackend backends.QueueBackend, topicBackend backends.TopicBackend, queueCapable, topicCapable bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "bridge <source> --to '<target command>'",
		Short: "Stream messages from a queue or topic to an external command (cross-broker relay)",
		Long: `Reads messages from a source and streams them as NDJSON to an external
command's stdin. The target command is typically another xmc binary's "send"
or "publish" with --ndjson, enabling lossless cross-broker forwarding in
either direction (queue->queue, queue->topic, topic->queue, topic->topic).

The source defaults to a queue; on brokers that also support topics, --topic
reads it as a topic (subscribe) instead. The target's topology is simply
whichever verb the --to command uses.

The target command runs as a long-lived subprocess; messages are streamed
one-by-one. --ndjson is auto-appended to the target if not present.

An xmc send/publish target confirms every record it has stored. The bridge keeps
the records it has read but not yet seen confirmed (at most about a thousand,
then it waits), and when the target fails or the bridge is interrupted it prints
exactly those to stdout as NDJSON, so nothing is lost; records the target stored
just before dying may repeat. Other targets (cat, a file, an older xmc) are
detected after a short wait and relayed without confirmations, where a failing
target can lose what it had not yet read; --no-ack skips that wait.

Examples:
  bridge orders --to 'kmc send orders-mirror'
  bridge events --topic --to 'kmc send events-archive'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return doBridge(cmd, args, queueBackend, topicBackend)
		},
	}

	cmd.Flags().String("to", "", "Target command to stream NDJSON to (required)")
	cmd.MarkFlagRequired("to") //nolint:errcheck
	cmd.Flags().Bool("no-ack", false, "Do not wait for the target to confirm each record (for targets that are not xmc send/publish, e.g. a filter pipeline)")
	if queueCapable && topicCapable {
		cmd.Flags().Bool("topic", false, "Read the source as a topic (subscribe) instead of a queue")
	}
	if topicCapable {
		cmd.Flags().StringP("group", "g", backends.DefaultGroupID, "Consumer group ID for the source subscription (topic source only)")
	}
	addForwardFlags(cmd)
	return cmd
}

// WrapBridgeCommand builds the real bridge command wired to lazy adapter
// factories: the source topology is resolved from --topic (or forced when the
// broker only supports one model) before the corresponding adapter is
// created, so only one connection is ever opened.
func WrapBridgeCommand(queueFactory QueueAdapterFactory, topicFactory TopicAdapterFactory) *cobra.Command {
	queueCapable, topicCapable := queueFactory != nil, topicFactory != nil
	cmd := NewBridgeCommand(nil, nil, queueCapable, topicCapable)
	cmd.RunE = func(c *cobra.Command, args []string) error {
		useTopic := resolveBridgeTopology(c, queueCapable, topicCapable)

		if useTopic {
			if topicFactory == nil {
				return fmt.Errorf("this broker does not support topic operations")
			}
			a, err := topicFactory()
			if err != nil {
				return err
			}
			defer closeAdapter(a)
			return doBridge(c, args, nil, a)
		}

		if queueFactory == nil {
			return fmt.Errorf("this broker does not support queue operations")
		}
		a, err := queueFactory()
		if err != nil {
			return err
		}
		defer closeAdapter(a)
		return doBridge(c, args, a, nil)
	}
	return cmd
}

// resolveBridgeTopology determines whether the bridge source is a queue or a
// topic. On a single-capability broker the sole available topology is forced;
// on a dual broker, --topic is read (it is only registered when both
// capabilities exist).
func resolveBridgeTopology(cmd *cobra.Command, queueCapable, topicCapable bool) bool {
	switch {
	case topicCapable && !queueCapable:
		return true
	case queueCapable && !topicCapable:
		return false
	default:
		useTopic, _ := cmd.Flags().GetBool("topic")
		return useTopic
	}
}

// The bridge ↔ target confirmation protocol. The bridge starts the target with
// bridgeAckEnv=1; an xmc send/publish --ndjson target then writes
// "#xmc-ack 0" when it starts and "#xmc-ack <n>" on stdout after each record it
// has stored (n = records stored so far). Every other stdout line is the
// target's own output and is passed through.
const (
	bridgeAckEnv    = "XMC_BRIDGE_ACK"
	bridgeAckPrefix = "#xmc-ack "
)

// Bridge tuning. Variables so tests can shrink them.
var (
	// bridgeBatchBytes is how much NDJSON the bridge collects before handing it to
	// the target. Bridge is the bulk-migration path, so records are batched instead
	// of costing one write(2) each; the batch is also flushed whenever the source
	// runs dry, so a trickle stream still reaches the target promptly.
	bridgeBatchBytes = 32 * 1024
	// The window of records read from the source but not yet confirmed. It
	// bounds both the memory the bridge holds and the number of records a hard
	// kill of the bridge itself could lose.
	bridgeWindowRecords = 1000
	bridgeWindowBytes   = 8 << 20
	// How long a target gets to say hello before it is treated as a target that
	// does not confirm. It only has to start the process and print a line.
	bridgeHelloWait = 2 * time.Second
	// A full window with no confirmation for this long means the target does not
	// confirm one-for-one (a filter that drops records, say): carry on without.
	bridgeStallWait = 30 * time.Second
)

// bridgeTarget is the long-lived subprocess a bridge streams NDJSON into. It is
// reaped by a goroutine so the bridge notices the moment it exits instead of
// only when the next write fails, and its stdout is read for confirmations.
type bridgeTarget struct {
	stdin   io.WriteCloser
	done    chan struct{} // closed once the process has exited and its stdout is drained
	waitErr error         // the process's exit status; valid after done is closed

	hello    chan struct{} // closed on the first confirmation line
	progress chan struct{} // signalled (never blocks) whenever a confirmation arrives

	mu           sync.Mutex
	helloSeen    bool
	acking       bool     // confirmations are being tracked for this run
	stalled      bool     // confirmations stopped coming and tracking was given up
	acked        uint64   // records the target reports as stored
	pending      [][]byte // NDJSON lines read from the source and not yet confirmed
	pendingFirst uint64   // sequence number of pending[0]
	pendingBytes int
}

func startBridgeTarget(ctx context.Context, target string, out, errw io.Writer, ack bool) (*bridgeTarget, error) {
	if !strings.Contains(target, "--ndjson") {
		target += " --ndjson"
	}
	proc := exec.CommandContext(ctx, systemShell(), "-c", target)
	proc.Stderr = errw
	if ack {
		proc.Env = append(os.Environ(), bridgeAckEnv+"=1")
	}
	stdin, err := proc.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	stdout, err := proc.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	if err := proc.Start(); err != nil {
		return nil, fmt.Errorf("start target command %q: %w", target, err)
	}

	t := &bridgeTarget{
		stdin:    stdin,
		done:     make(chan struct{}),
		hello:    make(chan struct{}),
		progress: make(chan struct{}, 1),
	}
	drained := make(chan struct{})
	go func() {
		t.pump(stdout, out)
		close(drained)
	}()
	go func() {
		<-drained // Wait closes the pipe: every read must be finished first
		t.waitErr = proc.Wait()
		close(t.done)
	}()
	return t, nil
}

// pump copies the target's stdout to out, consuming confirmation lines.
func (t *bridgeTarget) pump(r io.Reader, out io.Writer) {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if n, ok := parseAckLine(line); ok {
				t.onAck(n)
			} else {
				_, _ = out.Write(line)
			}
		}
		if err != nil {
			return
		}
	}
}

func parseAckLine(line []byte) (uint64, bool) {
	rest, ok := bytes.CutPrefix(line, []byte(bridgeAckPrefix))
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(string(bytes.TrimSpace(rest)), 10, 64)
	return n, err == nil
}

func (t *bridgeTarget) onAck(n uint64) {
	t.mu.Lock()
	if !t.helloSeen {
		t.helloSeen = true
		close(t.hello)
	}
	if n > t.acked {
		t.acked = n
	}
	for len(t.pending) > 0 && t.pendingFirst <= n {
		t.pendingBytes -= len(t.pending[0])
		t.pending[0] = nil
		t.pending = t.pending[1:]
		t.pendingFirst++
	}
	t.mu.Unlock()
	select {
	case t.progress <- struct{}{}:
	default:
	}
}

// startAcking decides, once, whether this run tracks confirmations.
func (t *bridgeTarget) startAcking() {
	t.mu.Lock()
	t.acking = t.helloSeen
	t.mu.Unlock()
}

func (t *bridgeTarget) isAcking() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.acking
}

// track remembers record seq (1-based, in source order) until it is confirmed.
func (t *bridgeTarget) track(seq uint64, line []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.acking {
		return
	}
	if len(t.pending) == 0 {
		t.pendingFirst = seq
	}
	t.pending = append(t.pending, bytes.Clone(line))
	t.pendingBytes += len(line)
}

func (t *bridgeTarget) windowFull() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.acking && (len(t.pending) >= bridgeWindowRecords || t.pendingBytes >= bridgeWindowBytes)
}

// belowLowWater reports whether the target has worked the backlog down to half
// the window (or confirmations are off), the point at which reading resumes.
func (t *bridgeTarget) belowLowWater() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.acking || (len(t.pending) <= bridgeWindowRecords/2 && t.pendingBytes <= bridgeWindowBytes/2)
}

// waitProgress blocks until a confirmation arrives. It returns false when the
// bridge should stop waiting (target gone, interrupted). After bridgeStallWait
// without progress it gives up on confirmations altogether and carries on.
func (t *bridgeTarget) waitProgress(ctx context.Context) bool {
	timer := time.NewTimer(bridgeStallWait)
	defer timer.Stop()
	select {
	case <-t.progress:
		return true
	case <-t.done:
		return false
	case <-ctx.Done():
		return false
	case <-timer.C:
		t.mu.Lock()
		// Stop tracking, but keep what is unconfirmed: if the target turns out
		// to be failing, it is all that is left of those records.
		t.acking, t.stalled = false, true
		t.mu.Unlock()
		log.Error("note: the target has confirmed nothing for %s; continuing without confirmations (use --no-ack for targets that do not confirm record by record)\n", bridgeStallWait)
		return true
	}
}

// unconfirmed returns the records read from the source that the target never
// confirmed, in order.
func (t *bridgeTarget) unconfirmed() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([][]byte(nil), t.pending...)
}

func (t *bridgeTarget) hasStalled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stalled
}

func (t *bridgeTarget) exited() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// lockedWriter serialises writes: the target's stdout is pumped from its own
// goroutine while the bridge itself prints summaries and recovered records.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func doBridge(cmd *cobra.Command, args []string, queueBackend backends.QueueBackend, topicBackend backends.TopicBackend) error {
	source := args[0]
	target, _ := cmd.Flags().GetString("to")
	groupID, _ := cmd.Flags().GetString("group")
	timeout := float32(getDuration(cmd, "timeout").Seconds())
	count, _ := cmd.Flags().GetInt("count")
	selector, _ := cmd.Flags().GetString("selector")
	quiet, _ := cmd.Flags().GetBool("quiet")
	noAck, _ := cmd.Flags().GetBool("no-ack")

	sf, err := ParseStreamingFlags(cmd)
	if err != nil {
		return err
	}

	out := &lockedWriter{w: cmd.OutOrStdout()}
	errw := cmd.ErrOrStderr()

	ctx, cancel := streamContext(cmd.Context(), sf.Duration)
	defer cancel()

	st, stopStats := startStats(sf.Stats, errw)
	defer stopStats()

	// Use cmd.Context(), not the --for-bounded ctx: exec.CommandContext kills the
	// process the instant its context is done, which would abort the target
	// mid-drain the moment --for expires, dropping whatever it hadn't yet published from
	// its stdin buffer. The bounded ctx still governs the read loop below; once it ends
	// (--for expiry, count reached, or Ctrl-C, which streamContext turns into a clean
	// stop), the final flush, closing the target's stdin and waiting for it let the
	// target finish gracefully via EOF and the summary is printed.
	tgt, err := startBridgeTarget(cmd.Context(), target, out, errw, !noAck)
	if err != nil {
		return err
	}

	// Before reading a single message from the source, find out whether the
	// target confirms records. A target that cannot even start (command not
	// found, bad flags) is then reported without having cost a message.
	if !noAck {
		hello := time.NewTimer(bridgeHelloWait)
		select {
		case <-tgt.hello:
		case <-tgt.done:
		case <-ctx.Done():
		case <-hello.C:
			log.Verbose("target did not confirm records within %s; relaying without confirmations", bridgeHelloWait)
		}
		hello.Stop()
		tgt.startAcking()
	}
	ackMode := tgt.isAcking()

	// A target that dies (bad credentials, unreachable broker, a record it
	// rejects) must stop the bridge at once: every further message would be
	// consumed from the source only to be lost.
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
	if tgt.exited() {
		stopLoop() // already gone: do not race the watcher below against the first read
	}
	go func() {
		select {
		case <-tgt.done:
			stopLoop()
		case <-loopCtx.Done():
		}
	}()

	// readFn abstracts over Receive (queue) / Subscribe (topic) for the source.
	// Verbosity is Normal like forward and move: the Quiet default means "data
	// only", which a lossless relay must never ask for.
	var readFn func(context.Context) (*backends.Message, error)
	var readErrLabel string
	if topicBackend != nil {
		readErrLabel = "subscribe from"
		readFn = func(ctx context.Context) (*backends.Message, error) {
			return topicBackend.Subscribe(ctx, backends.SubscribeOptions{
				Topic:       source,
				GroupID:     groupID,
				Timeout:     timeout,
				Wait:        false,
				Verbosity:   backends.VerbosityNormal,
				Selector:    selector,
				Acknowledge: true,
			})
		}
	} else {
		readErrLabel = "receive from"
		readFn = func(ctx context.Context) (*backends.Message, error) {
			return queueBackend.Receive(ctx, backends.ReceiveOptions{
				Queue:       source,
				Timeout:     timeout,
				Wait:        false,
				Acknowledge: true,
				Verbosity:   backends.VerbosityNormal,
				Selector:    selector,
			})
		}
	}

	var batch bytes.Buffer
	undelivered := 0
	// flush hands the collected records to the target. When that fails the
	// records are not lost: with confirmations they are still tracked and handed
	// back at the end; after a stall the ones the target never took are kept for
	// that hand-back; without confirmations they are printed now (complete
	// NDJSON, metadata included) so they can be fed to `send --ndjson`.
	var untaken []byte
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		n, err := tgt.stdin.Write(batch.Bytes())
		switch {
		case err == nil:
		case !ackMode:
			undelivered = recoverUndelivered(out, errw, batch.Bytes(), n)
		case tgt.hasStalled():
			untaken = bytes.Clone(notTaken(batch.Bytes(), n))
		}
		batch.Reset()
		return err
	}

	bridged := 0
	var readErr, writeErr error
loop:
	for count == 0 || bridged < count {
		if loopCtx.Err() != nil {
			break
		}
		// Window full: let the target catch up before taking more from the
		// source. The batch must go out first or nothing would ever be confirmed.
		// Resume at half the window, not at the first confirmation, or every
		// record after that would go out on its own.
		if tgt.windowFull() {
			if writeErr = flush(); writeErr != nil {
				break loop
			}
			for !tgt.belowLowWater() {
				if !tgt.waitProgress(loopCtx) {
					break loop
				}
			}
		}
		msg, err := readFn(loopCtx)
		if err != nil {
			// loopCtx.Err() catches the outer --for deadline, a kill signal and a
			// target that exited.
			if loopCtx.Err() != nil {
				break
			}
			// An empty poll (see backends.IsNoMessage) — keep looping.
			if backends.IsNoMessage(err) {
				// Source empty this poll: flush now so a trickle stream still
				// reaches the target promptly instead of sitting in the buffer.
				if writeErr = flush(); writeErr != nil {
					break
				}
				continue
			}
			readErr = fmt.Errorf("%s %s: %w", readErrLabel, source, err)
			break
		}

		var line bytes.Buffer
		if err := displayMessageNDJSON(&line, msg); err != nil {
			emitUndelivered(out, msg.Data)
			readErr = fmt.Errorf("encode message for target: %w", err)
			break
		}
		bridged++
		tgt.track(uint64(bridged), line.Bytes())
		batch.Write(line.Bytes())
		st.record(len(msg.Data))
		if !quiet && log.IsVerbose {
			_, _ = fmt.Fprintf(errw, "bridged message %d from %s\n", bridged, source)
		}
		if batch.Len() >= bridgeBatchBytes {
			if writeErr = flush(); writeErr != nil {
				break
			}
		}
	}

	// Whatever way the loop ended, records already consumed from the source
	// still go to the target (unless it is gone: then they are handed back).
	if writeErr == nil {
		writeErr = flush()
	}
	exitedEarly := tgt.exited()
	_ = tgt.stdin.Close()
	<-tgt.done

	// What the target never confirmed goes back to the operator, whether it
	// failed, was interrupted with the bridge, or simply stopped early.
	// After a stall a clean finish proves nothing is wrong (a filter may drop
	// records on purpose), so they are handed back only if something did fail.
	stalled := tgt.hasStalled()
	var unconfirmed [][]byte
	if ackMode && (!stalled || tgt.waitErr != nil || exitedEarly || writeErr != nil ||
		errors.Is(ctx.Err(), context.Canceled)) {
		unconfirmed = tgt.unconfirmed()
		for _, l := range bytes.SplitAfter(untaken, []byte{'\n'}) {
			if len(l) > 0 {
				unconfirmed = append(unconfirmed, l)
			}
		}
		handBack(out, errw, unconfirmed)
	}

	var suffix string
	switch {
	case stalled:
		if len(unconfirmed) > 0 {
			suffix = fmt.Sprintf(" (%d record(s) were printed to stdout as NDJSON; later ones read from %s may not have been delivered)", len(unconfirmed), source)
		}
	case ackMode:
		if len(unconfirmed) > 0 {
			suffix = fmt.Sprintf(" (%d unconfirmed message(s) were printed to stdout as NDJSON)", len(unconfirmed))
		}
	default:
		if n := bridged - undelivered; n > 0 {
			suffix = fmt.Sprintf(" (%d message(s) already read from %s may not have been delivered)", n, source)
		}
	}

	switch {
	case readErr != nil:
		return readErr
	case targetFailed(cmd.Context(), tgt.waitErr, exitedEarly):
		return fmt.Errorf("target command %q %s: %w%s",
			target, targetExitWhen(exitedEarly), targetExitCause(tgt.waitErr), suffix)
	case writeErr != nil:
		if !stalled {
			suffix = ""
		}
		return fmt.Errorf("write to target: %w%s", writeErr, suffix)
	}

	return summarizeForward(out, bridged-len(unconfirmed), source, target)
}

// handBack prints the records the target never confirmed to out, as the NDJSON
// they were sent in, and says so on errw. The target may already have stored
// some of them in its last moments, so a re-import can repeat a record.
func handBack(out, errw io.Writer, lines [][]byte) {
	if len(lines) == 0 {
		return
	}
	_, _ = fmt.Fprintf(errw, "%d record(s) were read from the source but not confirmed by the target; they follow on stdout as NDJSON (re-import with: send --ndjson; the target may have stored the first of them)\n", len(lines))
	for _, l := range lines {
		_, _ = out.Write(l)
	}
}

// notTaken returns the records of data that a failed Write did not fully
// deliver, written being how many leading bytes it accepted.
func notTaken(data []byte, written int) []byte {
	start := 0
	if written > 0 && written <= len(data) {
		start = bytes.LastIndexByte(data[:written], '\n') + 1
	}
	return data[start:]
}

// recoverUndelivered prints the NDJSON records of data that the target did not
// take (written is how many leading bytes the failed Write accepted) and tells
// the operator how to re-import them. The record that straddles the cut is
// included whole, since the target saw at most half of it. Returns the number
// of records printed. Only used for targets that do not confirm records.
func recoverUndelivered(out, errw io.Writer, data []byte, written int) int {
	rest := notTaken(data, written)
	n := bytes.Count(rest, []byte{'\n'})
	_, _ = fmt.Fprintf(errw, "target command stopped accepting records; %d undelivered record(s) follow on stdout as NDJSON (re-import with: send --ndjson)\n", n)
	_, _ = out.Write(rest)
	return n
}

// targetFailed decides whether the target's exit is a failure the bridge must
// report. Exiting before the bridge closed its stdin is always one (even with
// status 0: the target stopped reading while messages were still flowing). A
// non-zero status after a clean EOF is one too. Not failures: the user
// cancelling the command (the process is killed with the command context) and
// Ctrl-C, which the terminal delivers to the target as well.
func targetFailed(cmdCtx context.Context, waitErr error, exitedEarly bool) bool {
	if cmdCtx.Err() != nil {
		return false
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGINT {
			return false
		}
		return true
	}
	return exitedEarly
}

func targetExitWhen(exitedEarly bool) string {
	if exitedEarly {
		return "exited early"
	}
	return "failed"
}

func targetExitCause(waitErr error) error {
	if waitErr == nil {
		return errors.New("it stopped reading while messages were still being relayed")
	}
	return waitErr
}
