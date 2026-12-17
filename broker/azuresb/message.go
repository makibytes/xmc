//go:build azure

package azuresb

import (
	"maps"
	"strconv"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"

	"github.com/makibytes/xmc/broker/backends"
)

func toSBMessage(data []byte, props map[string]any, messageID, correlationID, replyTo, contentType, subject string, ttl int64) *azservicebus.Message {
	msg := &azservicebus.Message{
		Body: data,
	}

	if messageID != "" {
		msg.MessageID = &messageID
	}
	if correlationID != "" {
		msg.CorrelationID = &correlationID
	}
	if replyTo != "" {
		msg.ReplyTo = &replyTo
	}
	if contentType != "" {
		msg.ContentType = &contentType
	}
	if subject != "" {
		msg.Subject = &subject
	}
	if ttl > 0 {
		d := time.Duration(ttl) * time.Millisecond
		msg.TimeToLive = &d
	}

	// Service Bus speaks AMQP 1.0: application properties are typed on the
	// wire, so pass them through as-is like the other AMQP brokers.
	if len(props) > 0 {
		msg.ApplicationProperties = props
	}

	return msg
}

func sbToBackendMessage(msg *azservicebus.ReceivedMessage) *backends.Message {
	return sbToBackendMessageAt(msg, time.Now())
}

// sbToBackendMessageAt is sbToBackendMessage with an explicit clock, so the
// remaining-TTL arithmetic is testable.
func sbToBackendMessageAt(msg *azservicebus.ReceivedMessage, now time.Time) *backends.Message {
	result := &backends.Message{
		Data:             msg.Body,
		Properties:       make(map[string]any),
		InternalMetadata: make(map[string]any),
	}

	if msg.MessageID != "" {
		result.MessageID = msg.MessageID
	}
	if msg.CorrelationID != nil {
		result.CorrelationID = *msg.CorrelationID
	}
	if msg.ReplyTo != nil {
		result.ReplyTo = *msg.ReplyTo
	}
	if msg.ContentType != nil {
		result.ContentType = *msg.ContentType
	}
	if msg.Subject != nil {
		result.Subject = *msg.Subject
	}

	// Remaining lifetime: ExpiresAt (EnqueuedTime + TimeToLive) is the broker's
	// own deadline; fall back to the configured TimeToLive. Service Bus reports
	// a ~10675199-day TimeToLive for messages that never expire, which is "no
	// TTL", not a deadline to relay.
	switch {
	case msg.ExpiresAt != nil && !neverExpires(msg.TimeToLive):
		result.TTL = backends.RemainingTTL(*msg.ExpiresAt, now)
	case msg.TimeToLive != nil && !neverExpires(msg.TimeToLive):
		result.TTL = msg.TimeToLive.Milliseconds()
	}

	maps.Copy(result.Properties, msg.ApplicationProperties)

	if msg.SequenceNumber != nil {
		result.InternalMetadata["sequence-number"] = *msg.SequenceNumber
		// Service Bus itself assigns no message ID (MessageID is app-defined);
		// the sequence number is the broker-assigned identity. Back-fill when
		// the sender set none.
		if result.MessageID == "" {
			result.MessageID = strconv.FormatInt(*msg.SequenceNumber, 10)
		}
	}
	if msg.EnqueuedTime != nil {
		result.InternalMetadata["enqueued-time"] = msg.EnqueuedTime.String()
		result.Timestamp = *msg.EnqueuedTime
	}

	return result
}

// neverExpires reports whether a Service Bus TimeToLive means "no expiry": the
// service's default is time.Duration's maximum (~292 years, rendered as
// 10675199 days), and anything beyond a century is not a real deadline.
func neverExpires(ttl *time.Duration) bool {
	return ttl != nil && *ttl > 100*365*24*time.Hour
}
