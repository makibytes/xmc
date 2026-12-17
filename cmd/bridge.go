package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"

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

// bridgeBatchBytes is how much NDJSON the bridge collects before handing it to
// the target. Bridge is the bulk-migration path, so records are batched instead
// of costing one write(2) each; the batch is also flushed whenever the source
// runs dry, so a trickle stream still reaches the target promptly.
const bridgeBatchBytes = 32 * 1024

// bridgeTarget is the long-lived subprocess a bridge streams NDJSON into. It is
// reaped by a goroutine so the bridge notices the moment it exits instead of
// only when the next write fails.
type bridgeTarget struct {
	stdin   io.WriteCloser
	done    chan struct{} // closed once the process has exited
	waitErr error         // the process's exit status; valid after done is closed
}

func startBridgeTarget(ctx context.Context, target string, out, errw io.Writer) (*bridgeTarget, error) {
	proc, stdin, err := startTargetProcess(ctx, target, out, errw)
	if err != nil {
		return nil, err
	}
	t := &bridgeTarget{stdin: stdin, done: make(chan struct{})}
	go func() {
		t.waitErr = proc.Wait()
		close(t.done)
	}()
	return t, nil
}

func (t *bridgeTarget) exited() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func doBridge(cmd *cobra.Command, args []string, queueBackend backends.QueueBackend, topicBackend backends.TopicBackend) error {
	source := args[0]
	target, _ := cmd.Flags().GetString("to")
	groupID, _ := cmd.Flags().GetString("group")
	timeout := float32(getDuration(cmd, "timeout").Seconds())
	count, _ := cmd.Flags().GetInt("count")
	selector, _ := cmd.Flags().GetString("selector")
	quiet, _ := cmd.Flags().GetBool("quiet")

	sf, err := ParseStreamingFlags(cmd)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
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
	tgt, err := startBridgeTarget(cmd.Context(), target, out, errw)
	if err != nil {
		return err
	}

	// A target that dies (bad credentials, unreachable broker, a record it
	// rejects) must stop the bridge at once: every further message would be
	// consumed from the source only to be lost.
	loopCtx, stopLoop := context.WithCancel(ctx)
	defer stopLoop()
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
	// records are not lost: they are printed to stdout as NDJSON (complete,
	// metadata included) so they can be fed to `send --ndjson` as they are.
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		n, err := tgt.stdin.Write(batch.Bytes())
		if err != nil {
			undelivered = recoverUndelivered(out, errw, batch.Bytes(), n)
			batch.Reset()
			return err
		}
		batch.Reset()
		return nil
	}

	bridged := 0
	var readErr, writeErr error
	for count == 0 || bridged < count {
		if loopCtx.Err() != nil {
			break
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

		if err := displayMessageNDJSON(&batch, msg); err != nil {
			emitUndelivered(out, msg.Data)
			readErr = fmt.Errorf("encode message for target: %w", err)
			break
		}
		bridged++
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
	// still go to the target (unless it is gone, in which case they are
	// recovered on stdout).
	if writeErr == nil {
		writeErr = flush()
	}
	exitedEarly := tgt.exited()
	_ = tgt.stdin.Close()
	<-tgt.done

	switch {
	case readErr != nil:
		return readErr
	case targetFailed(tgt.waitErr, exitedEarly, cmd.Context()):
		// Bridge is an at-most-once hand-off: a record the target accepted into
		// its stdin may still never have been stored (the target can die before
		// it reads or publishes it), so only "read from the source" is certain.
		lost := ""
		if n := bridged - undelivered; n > 0 {
			lost = fmt.Sprintf(" (%d message(s) already read from %s may not have been delivered)", n, source)
		}
		return fmt.Errorf("target command %q %s: %w%s",
			target, targetExitWhen(exitedEarly), targetExitCause(tgt.waitErr), lost)
	case writeErr != nil:
		return fmt.Errorf("write to target: %w", writeErr)
	}

	return summarizeForward(out, bridged, source, target)
}

// recoverUndelivered prints the NDJSON records of data that the target did not
// take (written is how many leading bytes the failed Write accepted) and tells
// the operator how to re-import them. The record that straddles the cut is
// included whole, since the target saw at most half of it. Returns the number
// of records printed.
func recoverUndelivered(out, errw io.Writer, data []byte, written int) int {
	start := 0
	if written > 0 && written <= len(data) {
		start = bytes.LastIndexByte(data[:written], '\n') + 1
	}
	rest := data[start:]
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
func targetFailed(waitErr error, exitedEarly bool, cmdCtx context.Context) bool {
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

func startTargetProcess(ctx context.Context, target string, out, errw io.Writer) (*exec.Cmd, io.WriteCloser, error) {
	if !strings.Contains(target, "--ndjson") {
		target = target + " --ndjson"
	}

	proc := exec.CommandContext(ctx, systemShell(), "-c", target)
	proc.Stdout = out
	proc.Stderr = errw

	stdinPipe, err := proc.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("create stdin pipe: %w", err)
	}

	if err := proc.Start(); err != nil {
		return nil, nil, fmt.Errorf("start target command %q: %w", target, err)
	}

	return proc, stdinPipe, nil
}
