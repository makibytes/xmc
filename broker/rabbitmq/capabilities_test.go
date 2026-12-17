//go:build rabbitmq

package rabbitmq

import (
	"testing"
	"time"

	"github.com/makibytes/xmc/broker/amqpcommon"
	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports: a full
// AMQP message, group-id included, comes back without a key.
func TestRabbitMQ_ReportsDeclaredCapabilities(t *testing.T) {
	msg := amqpcommon.BuildMessage(amqpcommon.MessageArgs{
		Payload: []byte("x"), Subject: "s", GroupID: "g", CreationTime: time.Now(),
		Priority: 7, Durable: true, TTL: 60000,
	})
	got := backends.PopulatedFields(convertMessage(msg, false))
	if got != backends.CapsRabbitMQ.Reports {
		t.Errorf("adapter reports %q, CapsRabbitMQ.Reports declares %q", got, backends.CapsRabbitMQ.Reports)
	}
}
