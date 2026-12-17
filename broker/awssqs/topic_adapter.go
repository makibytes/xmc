//go:build aws

package awssqs

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/makibytes/xmc/broker/backends"
)

// TopicAdapter implements backends.TopicBackend for AWS SQS.
type TopicAdapter struct {
	sqsc            *sqs.Client
	snsc            *sns.Client
	topicARNs       map[string]string // topic name → ARN (CreateTopic is idempotent, but a request per publish is not free)
	subQueues       map[string]string // (topic|group) → ready subscriber queue URL
	ephemeralQueues []string
	subscriptions   []string
}

// NewTopicAdapter creates a TopicAdapter using the given connection arguments.
func NewTopicAdapter(args ConnArguments) (*TopicAdapter, error) {
	sqsc, snsc, err := Connect(context.Background(), args)
	if err != nil {
		return nil, err
	}
	return &TopicAdapter{sqsc: sqsc, snsc: snsc, topicARNs: make(map[string]string), subQueues: make(map[string]string)}, nil
}

// topicARN returns the ARN of the named topic, creating the topic on first use.
func (a *TopicAdapter) topicARN(ctx context.Context, name string) (string, error) {
	if arn, ok := a.topicARNs[name]; ok {
		return arn, nil
	}
	arn, err := ensureTopic(ctx, a.snsc, name)
	if err != nil {
		return "", err
	}
	a.topicARNs[name] = arn
	return arn, nil
}

// Publish publishes a message to a topic.
func (a *TopicAdapter) Publish(ctx context.Context, opts backends.PublishOptions) error {
	topicARN, err := a.topicARN(ctx, opts.Topic)
	if err != nil {
		return err
	}

	wm := encodeMessage(opts.Message, opts.Properties,
		opts.MessageID, opts.CorrelationID, opts.ReplyTo, opts.ContentType)
	body := wm.Body
	attrs := snsAttributes(wm.Attrs)

	input := &sns.PublishInput{
		TopicArn:          &topicARN,
		Message:           &body,
		MessageAttributes: attrs,
	}

	if gid := opts.Extra["message-group-id"]; gid != "" {
		input.MessageGroupId = &gid
	} else if opts.Key != "" && strings.HasSuffix(opts.Topic, ".fifo") {
		// -K maps to the FIFO ordering concept, MessageGroupId.
		input.MessageGroupId = &opts.Key
	}
	if did := opts.Extra["dedup-id"]; did != "" {
		input.MessageDeduplicationId = &did
	}

	_, err = a.snsc.Publish(ctx, input)
	return err
}

// Subscribe subscribes and receives a message from a topic.
func (a *TopicAdapter) Subscribe(ctx context.Context, opts backends.SubscribeOptions) (*backends.Message, error) {
	queueURL, err := a.ensureSubscriberQueue(ctx, opts)
	if err != nil {
		return nil, err
	}

	timeout := backends.TimeoutDuration(opts.Timeout, opts.Wait)
	return pollSQS(ctx, a.sqsc, queueURL, timeout, true, "subscriber queue for topic "+opts.Topic, 0)
}

// ensureSubscriberQueue creates, authorizes, and SNS-subscribes the backing
// SQS queue for (topic, group) once per adapter; later Subscribe calls reuse
// it without further admin calls. The queue name is scoped by the topic
// because SQS queue names are account-global — an unscoped group name would
// funnel two different topics into one queue.
func (a *TopicAdapter) ensureSubscriberQueue(ctx context.Context, opts backends.SubscribeOptions) (string, error) {
	cacheKey := opts.Topic + "|" + opts.GroupID
	if url, ok := a.subQueues[cacheKey]; ok {
		return url, nil
	}

	topicARN, err := a.topicARN(ctx, opts.Topic)
	if err != nil {
		return "", err
	}

	queueName, ephemeral := backends.ScopedSubscriptionName(opts, "-")

	queueURL, err := ensureQueue(ctx, a.sqsc, queueName)
	if err != nil {
		return "", err
	}
	if ephemeral {
		a.ephemeralQueues = append(a.ephemeralQueues, queueURL)
	}

	qARN, err := queueARN(ctx, a.sqsc, queueURL)
	if err != nil {
		return "", err
	}

	policy := allowSNSPolicy(qARN, topicARN)
	_, err = a.sqsc.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{
		QueueUrl: &queueURL,
		Attributes: map[string]string{
			string(sqstypes.QueueAttributeNamePolicy): policy,
		},
	})
	if err != nil {
		return "", fmt.Errorf("setting queue policy: %w", err)
	}

	subOut, err := a.snsc.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn:              &topicARN,
		Protocol:              new("sqs"),
		Endpoint:              &qARN,
		Attributes:            map[string]string{"RawMessageDelivery": "true"},
		ReturnSubscriptionArn: true,
	})
	if err != nil {
		return "", fmt.Errorf("subscribing queue to topic: %w", err)
	}
	// Only ephemeral subscriptions are torn down on Close; group and durable
	// ones stay subscribed so their queue keeps buffering while no subscriber
	// runs, matching the other brokers' subscription semantics.
	if ephemeral && subOut.SubscriptionArn != nil {
		a.subscriptions = append(a.subscriptions, *subOut.SubscriptionArn)
	}

	a.subQueues[cacheKey] = queueURL
	return queueURL, nil
}

// Close closes the connection to the broker.
func (a *TopicAdapter) Close() error {
	ctx := context.Background()

	for _, subARN := range a.subscriptions {
		_, _ = a.snsc.Unsubscribe(ctx, &sns.UnsubscribeInput{
			SubscriptionArn: &subARN,
		})
	}

	for _, queueURL := range a.ephemeralQueues {
		_, _ = a.sqsc.DeleteQueue(ctx, &sqs.DeleteQueueInput{
			QueueUrl: &queueURL,
		})
	}

	return nil
}
