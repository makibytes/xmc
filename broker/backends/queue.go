package backends

import (
	"context"
	"time"
)

// Browser is a non-destructive forward cursor over a queue's messages.
// Successive Next calls advance through the queue; messages are not removed.
// Close must be called when the browser is no longer needed.
type Browser interface {
	// Next returns the next message. Returns ErrNoMessageAvailable when the
	// queue is exhausted (or after a timeout with no new messages).
	Next(ctx context.Context) (*Message, error)
	// Close releases the underlying resources.
	Close() error
}

// BrowseBackend is an optional interface implemented by backends that support
// true non-destructive, cursor-based queue browsing.  When a QueueBackend also
// implements BrowseBackend, peek with -n 0 uses Browse so that every message in
// the queue is shown exactly once instead of the first message repeating forever.
type BrowseBackend interface {
	Browse(ctx context.Context, opts ReceiveOptions) (Browser, error)
}

// Message represents a generic message for queue operations
type Message struct {
	Data       []byte
	Properties map[string]any

	// Message metadata
	MessageID     string
	CorrelationID string
	ReplyTo       string
	ContentType   string
	Subject       string // Application-defined message purpose / JMSType (AMQP subject, Azure Subject); empty elsewhere
	// Priority is nil when the source broker has no per-message priority
	// (everything except the AMQP brokers and IBM MQ). nil is not the same as
	// 0: 0 is the lowest real priority, nil means "unknown", and a relay must
	// fall back to the default instead of demoting the message.
	Priority   *int
	Persistent bool
	Key        string // Partition/ordering key (Kafka, Pulsar, Google, AWS FIFO, AMQP group-id); empty for other brokers
	// TTL is the message's remaining time-to-live in milliseconds at receive
	// time (0 = no expiry known). Relays pass it on so a message cannot
	// outlive its original deadline by crossing a broker boundary. It is only
	// as accurate as the source: AMQP brokers (Artemis, RabbitMQ) do not age
	// the header TTL while a message waits, so it is exact only for messages
	// that carry an absolute-expiry-time (xmc sends one); otherwise it is the
	// original TTL, re-armed by the relay.
	TTL int64
	// Timestamp is the best available creation/publish time of the message
	// (zero when the source exposes none).
	Timestamp time.Time

	// Internal metadata (for display purposes)
	InternalMetadata map[string]any
}

// SendOptions contains options for sending messages to a queue
type SendOptions struct {
	Queue         string
	Message       []byte
	Properties    map[string]any
	MessageID     string
	CorrelationID string
	ReplyTo       string
	ContentType   string
	Subject       string // AMQP subject / Azure Subject; ignored by other brokers
	Priority      int
	Persistent    bool
	Key           string            // Partition/ordering key (Kafka, Pulsar, Google, AWS FIFO, AMQP group-id); ignored by other brokers
	TTL           int64             // Time-to-live in milliseconds (0 = no expiry)
	Timestamp     time.Time         // Origin creation time; only AMQP (creation-time) and Pulsar (event time) store it
	Extra         map[string]string // Broker-specific flags (e.g. fifo, qos, routing-type)
}

// ReceiveOptions contains options for receiving messages from a queue
type ReceiveOptions struct {
	Queue       string
	Timeout     float32
	Wait        bool
	Acknowledge bool // true = destructive read (get), false = browse (peek)
	Verbosity   Verbosity
	Selector    string            // JMS-style message selector expression
	Extra       map[string]string // Broker-specific flags (e.g. visibility-timeout, qos)
}

// QueueBackend defines the interface for queue-based messaging brokers
type QueueBackend interface {
	// Send sends a message to a queue
	Send(ctx context.Context, opts SendOptions) error

	// Receive receives a message from a queue
	Receive(ctx context.Context, opts ReceiveOptions) (*Message, error)

	// Close closes the connection to the broker
	Close() error
}

// QueueInfo contains basic information about a queue. JSON tags let this type
// double as the MCP server's queue-listing result, so a broker's management
// layer and its MCP tool report identical shapes.
type QueueInfo struct {
	Name          string `json:"name"`
	RoutingType   string `json:"routingType,omitempty"` // Artemis: ANYCAST/MULTICAST; empty elsewhere
	MessageCount  int64  `json:"messageCount"`
	ConsumerCount int    `json:"consumerCount"`
}

// QueueStats contains detailed statistics for a queue. JSON tags let this type
// double as the MCP server's queue-stats result (see QueueInfo).
type QueueStats struct {
	Name          string `json:"name"`
	MessageCount  int64  `json:"messageCount"`
	ConsumerCount int    `json:"consumerCount"`
	EnqueueCount  int64  `json:"enqueueCount"` // total messages enqueued (lifetime)
	DequeueCount  int64  `json:"dequeueCount"` // total messages dequeued (lifetime)
}
