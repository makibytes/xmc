//go:build azure

package azuresb

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus/admin"

	"github.com/makibytes/xmc/broker/backends"
)

// QueueAdapter implements backends.QueueBackend for Azure Service Bus.
type QueueAdapter struct {
	senderCache
	adm     *admin.Client
	ensured map[string]struct{} // queues confirmed to exist, to skip per-message admin calls
}

// NewQueueAdapter creates a QueueAdapter using the given connection arguments.
func NewQueueAdapter(args ConnArguments) (*QueueAdapter, error) {
	client, err := Connect(args)
	if err != nil {
		return nil, err
	}
	adm, err := AdminClient(args)
	if err != nil {
		client.Close(context.Background()) //nolint:errcheck
		return nil, err
	}
	return &QueueAdapter{
		senderCache: newSenderCache(client),
		adm:         adm,
		ensured:     make(map[string]struct{}),
	}, nil
}

// ensureQueueCached ensures the queue exists once per adapter; subsequent
// calls for the same queue skip the admin round-trip.
func (a *QueueAdapter) ensureQueueCached(ctx context.Context, name string) error {
	if _, ok := a.ensured[name]; ok {
		return nil
	}
	if err := ensureQueue(ctx, a.adm, name); err != nil {
		return err
	}
	a.ensured[name] = struct{}{}
	return nil
}

// Send sends a message to a queue.
func (a *QueueAdapter) Send(ctx context.Context, opts backends.SendOptions) error {
	if err := a.ensureQueueCached(ctx, opts.Queue); err != nil {
		return err
	}

	sender, err := a.getSender(opts.Queue)
	if err != nil {
		return err
	}

	msg := toSBMessage(opts.Message, opts.Properties,
		opts.MessageID, opts.CorrelationID, opts.ReplyTo, opts.ContentType, opts.Subject, opts.TTL)

	return sender.SendMessage(ctx, msg, nil)
}

// Receive receives a message from a queue.
func (a *QueueAdapter) Receive(ctx context.Context, opts backends.ReceiveOptions) (*backends.Message, error) {
	if err := a.ensureQueueCached(ctx, opts.Queue); err != nil {
		return nil, err
	}

	if !opts.Acknowledge {
		return a.peek(ctx, opts)
	}

	recv, err := a.client.NewReceiverForQueue(opts.Queue, nil)
	if err != nil {
		return nil, fmt.Errorf("creating receiver for queue %s: %w", opts.Queue, err)
	}
	defer recv.Close(ctx) //nolint:errcheck

	timeout := backends.TimeoutDuration(opts.Timeout, opts.Wait)
	receiveCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	msgs, err := recv.ReceiveMessages(receiveCtx, 1, nil)
	if err != nil {
		if receiveCtx.Err() != nil {
			return nil, backends.ErrNoMessageAvailable
		}
		return nil, fmt.Errorf("receiving from queue %s: %w", opts.Queue, err)
	}
	if len(msgs) == 0 {
		return nil, backends.ErrNoMessageAvailable
	}

	if err := recv.CompleteMessage(ctx, msgs[0], nil); err != nil {
		return nil, fmt.Errorf("acknowledging message: %w", err)
	}

	return sbToBackendMessage(msgs[0]), nil
}

func (a *QueueAdapter) peek(ctx context.Context, opts backends.ReceiveOptions) (*backends.Message, error) {
	recv, err := a.client.NewReceiverForQueue(opts.Queue, nil)
	if err != nil {
		return nil, fmt.Errorf("creating receiver for queue %s: %w", opts.Queue, err)
	}
	defer recv.Close(ctx) //nolint:errcheck

	timeout := backends.TimeoutDuration(opts.Timeout, opts.Wait)
	peekCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	msgs, err := recv.PeekMessages(peekCtx, 1, nil)
	if err != nil {
		if peekCtx.Err() != nil {
			return nil, backends.ErrNoMessageAvailable
		}
		return nil, fmt.Errorf("peeking queue %s: %w", opts.Queue, err)
	}
	if len(msgs) == 0 {
		return nil, backends.ErrNoMessageAvailable
	}

	return sbToBackendMessage(msgs[0]), nil
}

// Close closes the connection to the broker.
func (a *QueueAdapter) Close() error {
	ctx := context.Background()
	a.closeSenders(ctx)
	return a.client.Close(ctx)
}
