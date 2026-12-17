package backends

import "time"

// This file is the single place where a received Message is turned back into
// something that can be sent. forward, move and the NDJSON import all go
// through it, so a metadata field added to Message only has to be wired here
// (metadata_test.go fails when it is not) instead of in every relay command.

// PriorityOr returns *p, or def when the source reported no priority.
func PriorityOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// SendOptions converts a received message into the options for sending it,
// unchanged, to queue. Every metadata field is carried over; Extra stays nil
// because broker-specific flags belong to the destination, not the message.
func (m *Message) SendOptions(queue string) SendOptions {
	return SendOptions{
		Queue:         queue,
		Message:       m.Data,
		Properties:    m.Properties,
		MessageID:     m.MessageID,
		CorrelationID: m.CorrelationID,
		ReplyTo:       m.ReplyTo,
		ContentType:   m.ContentType,
		Subject:       m.Subject,
		Priority:      PriorityOr(m.Priority, DefaultPriority),
		Persistent:    m.Persistent,
		Key:           m.Key,
		TTL:           m.TTL,
		Timestamp:     m.Timestamp,
	}
}

// PublishOptions is SendOptions' counterpart for topics.
func (m *Message) PublishOptions(topic string) PublishOptions {
	return PublishOptions{
		Topic:         topic,
		Message:       m.Data,
		Key:           m.Key,
		Properties:    m.Properties,
		MessageID:     m.MessageID,
		CorrelationID: m.CorrelationID,
		ReplyTo:       m.ReplyTo,
		ContentType:   m.ContentType,
		Subject:       m.Subject,
		Priority:      PriorityOr(m.Priority, DefaultPriority),
		Persistent:    m.Persistent,
		TTL:           m.TTL,
		Timestamp:     m.Timestamp,
	}
}

// RemainingTTL returns the milliseconds left until deadline, for brokers that
// report an absolute expiry. It never returns 0 or less for a deadline that is
// still set: SendOptions.TTL == 0 means "no expiry", so a message that is
// about to expire must stay a (very) short-lived message instead of turning
// immortal when relayed. A zero deadline means "no expiry known" and yields 0.
func RemainingTTL(deadline, now time.Time) int64 {
	if deadline.IsZero() {
		return 0
	}
	return max(deadline.Sub(now).Milliseconds(), 1)
}

// AgedTTL is RemainingTTL for brokers that carry the original TTL in a header
// plus a record timestamp (Kafka, Pulsar): the remaining lifetime is the
// original TTL minus the time the message has already existed. ttlMs <= 0 means
// no TTL was stored. A zero created time (unknown age) returns the stored TTL.
func AgedTTL(ttlMs int64, created, now time.Time) int64 {
	if ttlMs <= 0 {
		return 0
	}
	if created.IsZero() {
		return ttlMs
	}
	return max(ttlMs-now.Sub(created).Milliseconds(), 1)
}
