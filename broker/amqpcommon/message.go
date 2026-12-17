package amqpcommon

import (
	"encoding/hex"
	"fmt"
	"time"

	"github.com/Azure/go-amqp"
	"github.com/makibytes/xmc/broker/backends"
)

// MessageArgs collects the broker-neutral fields for constructing an AMQP 1.0
// message. Broker-specific extras (e.g. Artemis routing annotations) are added
// by the caller on the returned message.
type MessageArgs struct {
	Payload       []byte
	ContentType   string
	CorrelationID string
	MessageID     string
	ReplyTo       string
	Subject       string    // AMQP properties.subject (JMSType on Artemis); omitted when empty
	GroupID       string    // AMQP properties.group-id; carries the canonical message Key (Artemis message grouping)
	CreationTime  time.Time // AMQP properties.creation-time; zero = omitted
	Priority      uint8
	Durable       bool
	TTL           int64 // milliseconds, 0 = no expiry
	// NoAbsoluteExpiry leaves properties.absolute-expiry-time unset and sends
	// the header TTL alone. By default a TTL is sent as both (what Qpid JMS
	// does), because brokers do not age the header TTL while a message waits:
	// only the absolute time lets a later reader — a relay, a JMS consumer —
	// see the real deadline. The catch is Artemis, which expires on the absolute
	// time using the *producer's* clock, so a producer clock running behind by
	// more than the TTL gets its messages expired on arrival.
	NoAbsoluteExpiry bool
	Properties       map[string]any
}

// BuildMessage constructs an AMQP 1.0 message, mapping the metadata fields to
// their native slots in the properties section (native-first policy, see
// backends/properties.go). Unset fields are omitted from the wire entirely
// instead of being transmitted as empty strings.
func BuildMessage(args MessageArgs) *amqp.Message {
	return buildMessageAt(args, time.Now())
}

// buildMessageAt is BuildMessage with an explicit clock, so the absolute
// expiry arithmetic is testable.
func buildMessageAt(args MessageArgs, now time.Time) *amqp.Message {
	message := amqp.NewMessage(args.Payload)
	message.Header = &amqp.MessageHeader{
		Durable:  args.Durable,
		Priority: args.Priority,
	}
	if args.TTL > 0 {
		message.Header.TTL = time.Duration(args.TTL) * time.Millisecond
	}

	props := &amqp.MessageProperties{}
	hasProps := false
	if args.MessageID != "" {
		props.MessageID = args.MessageID
		hasProps = true
	}
	if args.CorrelationID != "" {
		props.CorrelationID = args.CorrelationID
		hasProps = true
	}
	if args.ReplyTo != "" {
		props.ReplyTo = &args.ReplyTo
		hasProps = true
	}
	if args.ContentType != "" {
		props.ContentType = &args.ContentType
		hasProps = true
	}
	if args.Subject != "" {
		props.Subject = &args.Subject
		hasProps = true
	}
	if args.GroupID != "" {
		props.GroupID = &args.GroupID
		hasProps = true
	}
	if !args.CreationTime.IsZero() {
		props.CreationTime = &args.CreationTime
		hasProps = true
	}
	if args.TTL > 0 && !args.NoAbsoluteExpiry {
		expiry := now.Add(time.Duration(args.TTL) * time.Millisecond)
		props.AbsoluteExpiryTime = &expiry
		hasProps = true
	}
	if hasProps {
		message.Properties = props
	}

	if len(args.Properties) > 0 {
		message.ApplicationProperties = args.Properties
	}

	return message
}

// LinkDurability maps the persistent/durable flag to the AMQP link durability
// used for sender and receiver links.
func LinkDurability(durable bool) amqp.Durability {
	if durable {
		return amqp.DurabilityUnsettledState
	}
	return amqp.DurabilityNone
}

// ConvertAMQPToBackendMessage converts an AMQP 1.0 message to the common backend Message type.
// withMetadata controls whether AMQP header/properties debug strings are surfaced via InternalMetadata.
func ConvertAMQPToBackendMessage(msg *amqp.Message, withMetadata bool) *backends.Message {
	return convertAMQPToBackendMessage(msg, withMetadata, time.Now())
}

// convertAMQPToBackendMessage is ConvertAMQPToBackendMessage with an explicit
// clock, so the remaining-TTL arithmetic is testable.
func convertAMQPToBackendMessage(msg *amqp.Message, withMetadata bool, now time.Time) *backends.Message {
	result := &backends.Message{
		Data:       msg.GetData(),
		Properties: msg.ApplicationProperties,
	}
	if withMetadata {
		result.InternalMetadata = make(map[string]any)
	}

	if msg.Properties != nil {
		if msg.Properties.MessageID != nil {
			result.MessageID = IDString(msg.Properties.MessageID)
		}
		if msg.Properties.CorrelationID != nil {
			result.CorrelationID = IDString(msg.Properties.CorrelationID)
		}
		if msg.Properties.ReplyTo != nil {
			result.ReplyTo = *msg.Properties.ReplyTo
		}
		if msg.Properties.ContentType != nil {
			result.ContentType = *msg.Properties.ContentType
		}
		if msg.Properties.Subject != nil {
			result.Subject = *msg.Properties.Subject
		}
		// group-id is the AMQP counterpart of a partition/ordering key.
		if msg.Properties.GroupID != nil {
			result.Key = *msg.Properties.GroupID
		}
		if msg.Properties.CreationTime != nil {
			result.Timestamp = *msg.Properties.CreationTime
		}
		if withMetadata {
			result.InternalMetadata["MessageProperties"] = fmt.Sprintf("%+v", msg.Properties)
		}
	}

	// Remaining lifetime: an absolute expiry is authoritative (Artemis expires
	// on it); otherwise the header TTL as delivered. Artemis and RabbitMQ do
	// not age that header while the message waits (verified: still the full TTL
	// after 20 s in the queue), so without an absolute expiry this is the
	// original TTL, not the remainder — AMQP defines the header TTL as per-hop.
	// xmc sends both (see MessageArgs.NoAbsoluteExpiry), so its own messages
	// report the true remainder.
	if msg.Properties != nil && msg.Properties.AbsoluteExpiryTime != nil && !msg.Properties.AbsoluteExpiryTime.IsZero() {
		result.TTL = backends.RemainingTTL(*msg.Properties.AbsoluteExpiryTime, now)
	} else if msg.Header != nil && msg.Header.TTL > 0 {
		result.TTL = msg.Header.TTL.Milliseconds()
	}

	if msg.Header != nil {
		// Only a message that carries a header has a priority: go-amqp decodes
		// an absent priority field as the AMQP default 4, but no header at all
		// means the sender said nothing, which must not be relayed as 0.
		priority := int(msg.Header.Priority)
		result.Priority = &priority
		result.Persistent = msg.Header.Durable
		if withMetadata {
			result.InternalMetadata["Header"] = fmt.Sprintf("%+v", msg.Header)
		}
	}

	return result
}

// IDString renders an AMQP message-id / correlation-id as text. The wire type
// is any of string, ulong, uuid or binary; fmt's %v printed a binary ID as a
// list of byte values ("[12 34 255]"), which is neither readable nor usable as
// an ID on the next hop. Binary IDs follow the IBM MQ adapter's policy:
// printable ASCII stays text, anything else becomes hex.
func IDString(id any) string {
	switch v := id.(type) {
	case nil:
		return ""
	case string:
		return v
	case []byte:
		for _, b := range v {
			if b < 0x20 || b > 0x7e {
				return hex.EncodeToString(v)
			}
		}
		return string(v)
	case amqp.UUID:
		return v.String()
	default: // ulong and anything a future decoder adds
		return fmt.Sprintf("%v", v)
	}
}
