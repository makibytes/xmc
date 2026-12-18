package backends

import "strings"

// Field names one optional piece of per-message metadata that not every broker
// can carry. The always-available fields (payload, message ID, correlation ID,
// reply-to, content type, application properties) have a home on every broker
// — native slot or reserved property, see properties.go — so they are not
// listed here.
type Field uint16

// The optional metadata fields, one bit each so that a set of them is a Field.
const (
	FieldPriority Field = 1 << iota
	FieldPersistent
	FieldTTL
	FieldSubject
	FieldKey
	FieldTimestamp
)

// AllFields is every Field in display order.
var AllFields = []Field{FieldPriority, FieldPersistent, FieldTTL, FieldSubject, FieldKey, FieldTimestamp}

// Advisory fields never trigger a "dropped" note when a relayed record carries
// them: a relayed Persistent flag is moot on a broker that persists everything,
// and a Timestamp is informational (Kafka even refuses it on purpose, see
// topic_adapter.go). The rest — priority, TTL, subject, key — change how a
// message is routed, ordered or expired, so losing them deserves a word.
const Advisory = FieldPersistent | FieldTimestamp

// Has reports whether every field in o is set in f.
func (f Field) Has(o Field) bool { return f&o == o }

// String is the lower-case name used in notes ("priority", "ttl", ...). A set
// of fields prints comma-separated.
func (f Field) String() string {
	var names []string
	for _, x := range AllFields {
		if f&x != 0 {
			names = append(names, x.name())
		}
	}
	return strings.Join(names, ", ")
}

func (f Field) name() string {
	switch f {
	case FieldPriority:
		return "priority"
	case FieldPersistent:
		return "persistent"
	case FieldTTL:
		return "ttl"
	case FieldSubject:
		return "subject"
	case FieldKey:
		return "key"
	case FieldTimestamp:
		return "timestamp"
	}
	return "?"
}

// Capabilities is what one broker flavour does with the optional metadata
// fields. It is declared once per flavour (the Caps* variables below), handed to
// cmd.BrokerSpec, and drives: the "ignored" notes for explicit flags, the note
// when imported NDJSON records carry a field the target cannot store, and the
// matrix in docs/BROKERS.md (a test fails when the two diverge).
type Capabilities struct {
	// Stores are the fields send and publish keep on the wire.
	Stores Field
	// TopicStores are additionally honoured by publish only (RabbitMQ reads a
	// key as the routing key there, but sends nothing for it to a queue).
	TopicStores Field
	// Reports are the fields a read command fills in. Differs from Stores
	// where the protocol is read-only for a field (Timestamp).
	Reports Field
	// Selectors is true when the broker filters on a selector expression (-S).
	Selectors bool
}

// StoresFor returns the fields kept by send (topic=false) or publish.
func (c Capabilities) StoresFor(topic bool) Field {
	if topic {
		return c.Stores | c.TopicStores
	}
	return c.Stores
}

// Dropped returns the fields of used that this broker would silently lose on
// send/publish, leaving out the Advisory ones.
func (c Capabilities) Dropped(used Field, topic bool) Field {
	return used &^ c.StoresFor(topic) &^ Advisory
}

// The per-flavour declarations. Each broker entry file points BrokerSpec at its
// own; TestCapabilityMatrix_MatchesDocs keeps docs/BROKERS.md in step, and the
// flavour's message-conversion test pins Reports to what its adapter fills in.
var (
	// AMQP 1.0: all native (properties.subject / group-id / creation-time,
	// header priority / durable / ttl).
	CapsArtemis = Capabilities{
		Stores:    FieldPriority | FieldPersistent | FieldTTL | FieldSubject | FieldKey | FieldTimestamp,
		Reports:   FieldPriority | FieldPersistent | FieldTTL | FieldSubject | FieldKey | FieldTimestamp,
		Selectors: true,
	}
	// RabbitMQ: as Artemis, but a key is the routing key (publish only), never a group-id.
	CapsRabbitMQ = Capabilities{
		Stores:      FieldPriority | FieldPersistent | FieldTTL | FieldSubject | FieldTimestamp,
		TopicStores: FieldKey,
		Reports:     FieldPriority | FieldPersistent | FieldTTL | FieldSubject | FieldTimestamp,
		Selectors:   true,
	}
	// IBM MQ: MQMD priority / persistence / expiry; PutDateTime is read-only.
	CapsIBMMQ = Capabilities{
		Stores:    FieldPriority | FieldPersistent | FieldTTL,
		Reports:   FieldPriority | FieldPersistent | FieldTTL | FieldTimestamp,
		Selectors: true,
	}
	CapsAzure = Capabilities{
		Stores:  FieldTTL | FieldSubject,
		Reports: FieldTTL | FieldSubject | FieldTimestamp,
	}
	// Kafka: record time is retention-relevant, so a Timestamp is never written.
	CapsKafka = Capabilities{
		Stores:  FieldTTL | FieldKey,
		Reports: FieldTTL | FieldKey | FieldTimestamp,
	}
	CapsPulsar = Capabilities{
		Stores:  FieldTTL | FieldKey | FieldTimestamp,
		Reports: FieldTTL | FieldKey | FieldTimestamp,
	}
	// MQTT 5 (the default). 3.1.1 has no slot for any of this and rejects it.
	// -d has no effect: delivery is governed by --qos.
	CapsMQTT = Capabilities{
		Stores:  FieldTTL,
		Reports: FieldTTL,
	}
	// NATS: JetStream stores every message durably; headers carry no more.
	CapsNATS = Capabilities{
		Reports: FieldTimestamp,
	}
	CapsRedis = Capabilities{
		Stores:  FieldKey,
		Reports: FieldKey | FieldTimestamp,
	}
	CapsGoogle = Capabilities{
		Stores:  FieldKey, // OrderingKey
		Reports: FieldKey | FieldTimestamp,
	}
	// AWS: the key is the MessageGroupId, which only FIFO queues/topics have.
	CapsAWS = Capabilities{
		Stores:  FieldKey,
		Reports: FieldKey | FieldTimestamp,
	}
)

// NamedCapabilities pairs a flavour's binary-facing name with its declaration.
type NamedCapabilities struct {
	Name string // broker name as shown in docs
	Caps Capabilities
}

// AllCapabilities lists every flavour in documentation order.
var AllCapabilities = []NamedCapabilities{
	{"Artemis", CapsArtemis},
	{"RabbitMQ", CapsRabbitMQ},
	{"IBM MQ", CapsIBMMQ},
	{"Azure Service Bus", CapsAzure},
	{"Kafka", CapsKafka},
	{"Pulsar", CapsPulsar},
	{"MQTT 5", CapsMQTT},
	{"NATS", CapsNATS},
	{"Redis", CapsRedis},
	{"Google Pub/Sub", CapsGoogle},
	{"AWS SQS/SNS", CapsAWS},
}

// PopulatedFields returns the optional fields m actually carries. Adapter
// tests compare it with Capabilities.Reports.
func PopulatedFields(m *Message) Field {
	var f Field
	if m.Priority != nil {
		f |= FieldPriority
	}
	if m.Persistent {
		f |= FieldPersistent
	}
	if m.TTL > 0 {
		f |= FieldTTL
	}
	if m.Subject != "" {
		f |= FieldSubject
	}
	if m.Key != "" {
		f |= FieldKey
	}
	if !m.Timestamp.IsZero() {
		f |= FieldTimestamp
	}
	return f
}

// SendOptionsFields returns the optional fields a send carries. A priority
// equal to DefaultPriority counts as "not set": it is what a record without a
// priority becomes, and dropping the default loses nothing.
func SendOptionsFields(o SendOptions) Field {
	return optionalFields(o.Priority, o.Persistent, o.TTL, o.Subject, o.Key, o.Timestamp.IsZero())
}

// PublishOptionsFields is SendOptionsFields for publish.
func PublishOptionsFields(o PublishOptions) Field {
	return optionalFields(o.Priority, o.Persistent, o.TTL, o.Subject, o.Key, o.Timestamp.IsZero())
}

func optionalFields(priority int, persistent bool, ttl int64, subject, key string, noTimestamp bool) Field {
	var f Field
	if priority != DefaultPriority {
		f |= FieldPriority
	}
	if persistent {
		f |= FieldPersistent
	}
	if ttl > 0 {
		f |= FieldTTL
	}
	if subject != "" {
		f |= FieldSubject
	}
	if key != "" {
		f |= FieldKey
	}
	if !noTimestamp {
		f |= FieldTimestamp
	}
	return f
}
