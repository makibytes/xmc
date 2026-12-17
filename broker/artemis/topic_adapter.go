//go:build artemis

package artemis

import (
	"context"

	"github.com/Azure/go-amqp"
	"github.com/makibytes/xmc/broker/amqpcommon"
	"github.com/makibytes/xmc/broker/backends"
)

// TopicAdapter adapts Artemis to the TopicBackend interface
type TopicAdapter struct {
	connection *amqp.Conn
	session    *amqp.Session
	sendCache  amqpcommon.SenderCache
	recvCache  amqpcommon.ReceiverCache
}

// NewTopicAdapter creates a new Artemis topic adapter
func NewTopicAdapter(connArgs ConnArguments) (*TopicAdapter, error) {
	connection, session, err := Connect(connArgs)
	if err != nil {
		return nil, err
	}

	return &TopicAdapter{
		connection: connection,
		session:    session,
	}, nil
}

// Publish implements backends.TopicBackend
func (a *TopicAdapter) Publish(ctx context.Context, opts backends.PublishOptions) error {
	multicast := true // Topic = MULTICAST by default
	if rt, ok := opts.Extra["routing-type"]; ok {
		multicast = rt != "anycast"
	}

	args := SendArguments{
		Address:       opts.Topic,
		Message:       opts.Message,
		Properties:    opts.Properties,
		MessageID:     opts.MessageID,
		CorrelationID: opts.CorrelationID,
		ReplyTo:       opts.ReplyTo,
		ContentType:   opts.ContentType,
		Subject:       opts.Subject,
		GroupID:       opts.Key,
		Timestamp:     opts.Timestamp,
		Priority:      uint8(opts.Priority),
		Durable:       opts.Persistent,
		Multicast:     multicast,
		TTL:           opts.TTL,

		NoAbsoluteExpiry: opts.Extra["no-absolute-expiry"] == "true",
	}

	return SendMessage(ctx, a.session, &a.sendCache, args)
}

// Subscribe implements backends.TopicBackend
func (a *TopicAdapter) Subscribe(ctx context.Context, opts backends.SubscribeOptions) (*backends.Message, error) {
	// Durable subscriptions are named per (group, topic): Artemis creates the
	// backing multicast queue after the link name, and link names live in a
	// global namespace — an unscoped group name would collide across topics.
	subscriptionName := opts.GroupID
	if opts.Durable && subscriptionName != "" {
		subscriptionName = subscriptionName + "." + opts.Topic
	}

	args := ReceiveArguments{
		Acknowledge:         true, // Always acknowledge for topics
		DurableSubscription: opts.Durable,
		Multicast:           true, // Topic = MULTICAST
		Queue:               opts.Topic,
		Selector:            opts.Selector,
		SubscriptionName:    subscriptionName,
		Timeout:             opts.Timeout,
		Wait:                opts.Wait,
	}

	message, err := ReceiveMessage(ctx, a.session, &a.recvCache, args)
	if err != nil {
		return nil, err
	}
	if message == nil {
		return nil, backends.ErrNoMessageAvailable
	}

	return amqpcommon.ConvertAMQPToBackendMessage(message, opts.Verbosity >= backends.VerbosityVerbose), nil
}

// Close implements backends.TopicBackend
func (a *TopicAdapter) Close() error {
	_ = a.sendCache.Close()
	_ = a.recvCache.Close()
	if a.session != nil {
		_ = a.session.Close(context.Background())
	}
	if a.connection != nil {
		return a.connection.Close()
	}
	return nil
}
