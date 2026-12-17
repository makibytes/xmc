//go:build nats

package nats

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	natsclient "github.com/nats-io/nats.go"

	"github.com/makibytes/xmc/broker/backends"
)

// QueueAdapter adapts NATS JetStream to the QueueBackend interface.
type QueueAdapter struct {
	nc              *natsclient.Conn
	js              natsclient.JetStreamContext
	consumers       map[string]*natsclient.Subscription // cached pull subscribers, keyed by queue name
	ensuredSubjects map[string]string                   // stream name -> effective subject, confirmed this process
}

// NewQueueAdapter creates a new NATS JetStream queue adapter.
func NewQueueAdapter(connArgs ConnArguments) (*QueueAdapter, error) {
	nc, js, err := ConnectWithJetStream(connArgs)
	if err != nil {
		return nil, err
	}

	return &QueueAdapter{
		nc:              nc,
		js:              js,
		consumers:       make(map[string]*natsclient.Subscription),
		ensuredSubjects: make(map[string]string),
	}, nil
}

// Send implements backends.QueueBackend.
func (a *QueueAdapter) Send(_ context.Context, opts backends.SendOptions) error {
	sn := streamName(opts.Queue)
	if opts.Extra["stream"] != "" {
		sn = opts.Extra["stream"]
	}
	subject, err := a.ensureStreamWithName(sn, queueSubject(opts.Queue))
	if err != nil {
		return err
	}

	msg := natsclient.NewMsg(subject)
	msg.Data = opts.Message

	// Deliberately NOT mapped to Nats-Msg-Id: that header triggers JetStream's
	// duplicate-window dedup, which would silently drop repeat sends carrying
	// the same --message-id (e.g. send -n 5) — no other broker behaves that way.
	if opts.MessageID != "" {
		msg.Header.Set(backends.PropMessageID, opts.MessageID)
	}
	if opts.CorrelationID != "" {
		msg.Header.Set(backends.PropCorrelationID, opts.CorrelationID)
	}
	if opts.ReplyTo != "" {
		msg.Header.Set(backends.PropReplyTo, opts.ReplyTo)
	}
	if opts.ContentType != "" {
		msg.Header.Set(backends.PropContentType, opts.ContentType)
	}
	setProperties(msg.Header, opts.Properties)

	_, err = a.js.PublishMsg(msg)
	return err
}

// Receive implements backends.QueueBackend.
func (a *QueueAdapter) Receive(_ context.Context, opts backends.ReceiveOptions) (*backends.Message, error) {
	sn := streamName(opts.Queue)
	if opts.Extra["stream"] != "" {
		sn = opts.Extra["stream"]
	}
	subject, err := a.ensureStreamWithName(sn, queueSubject(opts.Queue))
	if err != nil {
		return nil, err
	}

	sub, err := a.getOrCreateConsumer(opts.Queue, sn, subject)
	if err != nil {
		return nil, err
	}

	timeout := backends.TimeoutDuration(opts.Timeout, opts.Wait)

	msgs, err := sub.Fetch(1, natsclient.MaxWait(timeout))
	if err != nil {
		if errors.Is(err, natsclient.ErrTimeout) {
			return nil, backends.ErrNoMessageAvailable
		}
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, backends.ErrNoMessageAvailable
	}

	m := msgs[0]
	if opts.Acknowledge {
		// AckSync waits for server confirmation, ensuring the message is deleted
		// before the next Fetch on the same consumer.
		if err := m.AckSync(); err != nil {
			return nil, fmt.Errorf("acknowledging message: %w", err)
		}
	} else {
		if err := m.Nak(); err != nil {
			return nil, fmt.Errorf("nacking message: %w", err)
		}
	}

	return natsToBackendMessage(m), nil
}

// getOrCreateConsumer returns a cached pull subscriber for the given queue,
// creating one if it doesn't exist. subject is the stream's actual effective
// subject (from ensureStreamWithName), not a fresh queueSubject(queue)
// recomputation — the latter would mismatch when queue is an already-resolved
// stream name (e.g. from the AI shell sidebar).
func (a *QueueAdapter) getOrCreateConsumer(queue, sn, subject string) (*natsclient.Subscription, error) {
	if sub, ok := a.consumers[queue]; ok {
		return sub, nil
	}

	sub, err := a.js.PullSubscribe(subject, "xmc-consumer",
		natsclient.BindStream(sn),
	)
	if err != nil {
		return nil, fmt.Errorf("creating pull subscriber: %w", err)
	}

	a.consumers[queue] = sub
	return sub, nil
}

// Close implements backends.QueueBackend.
func (a *QueueAdapter) Close() error {
	for _, sub := range a.consumers {
		sub.Unsubscribe() //nolint:errcheck
	}
	if a.nc != nil {
		a.nc.Close()
	}
	return nil
}

// ensureStreamWithName makes sure a WorkQueue stream named name exists and
// routes subject, creating it if needed, and returns the subject actually in
// effect. That is usually just subject, but when the stream already exists
// and doesn't route it, its own first bound subject is returned instead: this
// happens when name is an already-resolved stream name (e.g. relisted by the
// AI shell sidebar) rather than a fresh call of streamName() on the original
// bare queue name — the stream's exact-case subject cannot be recovered from
// the uppercased stream name, so recomputing it would produce the wrong one.
func (a *QueueAdapter) ensureStreamWithName(name, subject string) (string, error) {
	if s, ok := a.ensuredSubjects[name]; ok {
		return s, nil
	}

	info, err := a.js.StreamInfo(name)
	if err == nil {
		if info.Config.Retention != natsclient.WorkQueuePolicy {
			return "", fmt.Errorf("stream %s has retention %v, expected WorkQueuePolicy", name, info.Config.Retention)
		}
		effective := subject
		if !slices.Contains(info.Config.Subjects, subject) && len(info.Config.Subjects) > 0 {
			effective = info.Config.Subjects[0]
		}
		a.ensuredSubjects[name] = effective
		return effective, nil
	}
	if !errors.Is(err, natsclient.ErrStreamNotFound) {
		return "", fmt.Errorf("fetching stream %s: %w", name, err)
	}

	_, err = a.js.AddStream(&natsclient.StreamConfig{
		Name:      name,
		Subjects:  []string{subject},
		Retention: natsclient.WorkQueuePolicy,
	})
	if err != nil {
		return "", fmt.Errorf("creating stream %s: %w", name, err)
	}
	a.ensuredSubjects[name] = subject
	return subject, nil
}

// streamName returns the JetStream stream name for a queue. JetStream stream
// names must not contain dots, spaces, wildcards or path separators, so every
// character outside [A-Za-z0-9_] maps to '_' (dashes included, preserving the
// historical naming for dash-separated queues).
func streamName(queue string) string {
	// Idempotent: callers that already hold a resolved stream name (e.g. the
	// AI shell sidebar, which lists and re-submits JetStream's own
	// info.Config.Name) must not have it re-prefixed into a nonexistent
	// "XMC_Q_XMC_Q_..." stream.
	if strings.HasPrefix(queue, "XMC_Q_") {
		return queue
	}
	mapped := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			return r
		default:
			return '_'
		}
	}, queue)
	return "XMC_Q_" + strings.ToUpper(mapped)
}

// queueSubject returns the NATS subject for a queue.
func queueSubject(queue string) string {
	return fmt.Sprintf("xmc.queue.%s", queue)
}

// natsToBackendMessage converts a NATS message to a backends.Message,
// extracting the four reserved metadata keys into the typed fields so that
// request/reply and -F templating work consistently with other brokers.
func natsToBackendMessage(msg *natsclient.Msg) *backends.Message {
	var seqID string
	var ts time.Time
	// Metadata is only available on JetStream deliveries (it is parsed from
	// the ack reply subject); core NATS messages have none.
	if meta, err := msg.Metadata(); err == nil {
		seqID = meta.Stream + ":" + strconv.FormatUint(meta.Sequence.Stream, 10)
		ts = meta.Timestamp
	}
	return headersToBackendMessage(msg.Data, msg.Header, seqID, ts)
}

// headersToBackendMessage builds a backends.Message from payload and headers;
// shared by the live-delivery path (*nats.Msg) and the browse path
// (*nats.RawStreamMsg), which carry the same header type but different shells.
// seqID is the broker-assigned identity ("<stream>:<stream-sequence>") used to
// back-fill MessageID when the sender set none; empty for core NATS messages,
// which are not stored and have no broker-assigned identity. ts is the time
// JetStream stored the message (zero for core NATS).
func headersToBackendMessage(data []byte, header natsclient.Header, seqID string, ts time.Time) *backends.Message {
	result := &backends.Message{
		Data:       data,
		Properties: make(map[string]any),
		Timestamp:  ts,
	}
	for k, vals := range header {
		if len(vals) == 0 {
			continue
		}
		v := vals[0]
		switch k {
		case backends.PropMessageID:
			result.MessageID = v
		case backends.PropCorrelationID:
			result.CorrelationID = v
		case backends.PropReplyTo:
			result.ReplyTo = v
		case backends.PropContentType:
			result.ContentType = v
		case natsclient.MsgIdHdr:
			// NATS-internal dedup header; don't leak into user properties.
		default:
			result.Properties[k] = v
		}
	}
	// Back-fill with the broker-assigned stream coordinate when the sender
	// set no message ID.
	if result.MessageID == "" {
		result.MessageID = seqID
	}
	return result
}
