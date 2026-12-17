//go:build artemis

// Package artemis implements the Apache Artemis (AMQP 1.0) broker backend.
package artemis

import "time"

// SendArguments holds the parameters for sending a message to Artemis.
type SendArguments struct {
	Address       string
	ContentType   string
	CorrelationID string
	Durable       bool
	Message       []byte
	MessageID     string
	Multicast     bool
	Priority      uint8
	Properties    map[string]any
	ReplyTo       string
	Subject       string    // AMQP subject (JMSType)
	GroupID       string    // AMQP group-id: Artemis message grouping, carries the canonical message Key
	Timestamp     time.Time // AMQP creation-time
	TTL           int64     // Time-to-live in milliseconds
	// NoAbsoluteExpiry sends the header TTL only (--no-absolute-expiry); see
	// amqpcommon.MessageArgs.NoAbsoluteExpiry for why Artemis needs the switch.
	NoAbsoluteExpiry bool
}

// ReceiveArguments holds the parameters for receiving a message from Artemis.
type ReceiveArguments struct {
	Acknowledge         bool
	DurableSubscription bool
	Multicast           bool
	Queue               string
	Selector            string
	SubscriptionName    string
	Timeout             float32
	Wait                bool
}
