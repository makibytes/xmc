//go:build rabbitmq

package rabbitmq

import (
	"github.com/Azure/go-amqp"

	"github.com/makibytes/xmc/broker/amqpcommon"
	"github.com/makibytes/xmc/broker/backends"
)

// convertMessage converts a received AMQP message for RabbitMQ.
//
// Unlike Artemis, RabbitMQ does not act on the AMQP group-id, and the topic
// adapter already gives PublishOptions.Key a routing meaning (a bare topic name
// plus a key addresses /exchanges/<topic>/<key>, see topicAddress). Mapping
// group-id to Message.Key here would therefore turn a relayed message's group
// into a routing key, so the key is left empty on RabbitMQ.
func convertMessage(msg *amqp.Message, withMetadata bool) *backends.Message {
	m := amqpcommon.ConvertAMQPToBackendMessage(msg, withMetadata)
	m.Key = ""
	return m
}
