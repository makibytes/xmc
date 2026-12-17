//go:build rabbitmq

package rabbitmq

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"strings"

	"github.com/makibytes/xmc/broker/backends"
)

// ManagementArgs holds parameters for RabbitMQ management operations
type ManagementArgs struct {
	Server   string
	User     string
	Password string
}

// ManagementFor returns the management API parameters for an AMQP connection.
func ManagementFor(c ConnArguments) ManagementArgs {
	return ManagementArgs{Server: c.Server, User: c.User, Password: c.Password}
}

// managementBaseOverride, when non-empty, replaces the management API base URL
// derived from the AMQP server URL. Used by integration tests, where the
// container remaps the management port.
var managementBaseOverride string

// managementURL converts the AMQP server URL to RabbitMQ Management API URL
func managementURL(amqpServer string) (string, error) {
	if managementBaseOverride != "" {
		return managementBaseOverride, nil
	}
	u, err := url.Parse(amqpServer)
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	// RabbitMQ management API defaults to port 15672
	return fmt.Sprintf("http://%s:15672/api", host), nil
}

// QueueInfo and QueueStats are aliases for the backends types (rather than
// broker-local shadow types), so callers (including the MCP tool wiring in
// broker/rabbitmq.go) can use either name interchangeably.
type QueueInfo = backends.QueueInfo

// QueueStats is an alias for backends.QueueStats; see the QueueInfo comment above.
type QueueStats = backends.QueueStats

// ListQueues lists all queues via the RabbitMQ Management API
func ListQueues(args ManagementArgs) ([]QueueInfo, error) {
	base, err := managementURL(args.Server)
	if err != nil {
		return nil, err
	}

	body, err := backends.MgmtGet(base+"/queues", args.User, args.Password)
	if err != nil {
		return nil, err
	}

	var rawQueues []struct {
		Name      string `json:"name"`
		Messages  int64  `json:"messages"`
		Consumers int    `json:"consumers"`
		Vhost     string `json:"vhost"`
	}
	if err := json.Unmarshal(body, &rawQueues); err != nil {
		return nil, fmt.Errorf("failed to parse queue list: %w", err)
	}

	var queues []QueueInfo
	for _, q := range rawQueues {
		queues = append(queues, QueueInfo{
			Name:          q.Name,
			MessageCount:  q.Messages,
			ConsumerCount: q.Consumers,
		})
	}

	return queues, nil
}

// PurgeQueue removes all messages from a queue via the RabbitMQ Management API
// and returns the number of messages purged. The purge endpoint itself reports
// no count, so the queue's message count is read just before purging.
func PurgeQueue(args ManagementArgs, queue string) (int64, error) {
	stats, err := GetQueueStats(args, queue)
	if err != nil {
		return 0, err
	}

	base, err := managementURL(args.Server)
	if err != nil {
		return 0, err
	}

	_, err = backends.MgmtDelete(base+fmt.Sprintf("/queues/%%2F/%s/contents", url.PathEscape(queue)), args.User, args.Password)
	if err != nil {
		return 0, err
	}
	return stats.MessageCount, nil
}

// DeclareSubscriptionQueue creates the backing queue for a topic subscription.
// Queues are always durable (RabbitMQ 4.x deprecates transient non-exclusive
// queues); ephemeral subscriptions get a 5-minute x-expires so they clean
// themselves up if the process dies without deleting them on Close.
func DeclareSubscriptionQueue(args ManagementArgs, queue string, ephemeral bool) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	cfg := map[string]any{"durable": true}
	if ephemeral {
		cfg["arguments"] = map[string]any{"x-expires": 300000}
	}
	body, _ := json.Marshal(cfg)
	return backends.MgmtPut(base+fmt.Sprintf("/queues/%%2F/%s", url.PathEscape(queue)), body, args.User, args.Password)
}

// CreateQueue creates a queue via the RabbitMQ Management API.
func CreateQueue(args ManagementArgs, queue string) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	body, _ := json.Marshal(map[string]any{"durable": true})
	return backends.MgmtPut(base+fmt.Sprintf("/queues/%%2F/%s", url.PathEscape(queue)), body, args.User, args.Password)
}

// DeleteQueue deletes a queue via the RabbitMQ Management API.
func DeleteQueue(args ManagementArgs, queue string) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	_, err = backends.MgmtDelete(base+fmt.Sprintf("/queues/%%2F/%s", url.PathEscape(queue)), args.User, args.Password)
	return err
}

// CreateExchange creates an exchange via the RabbitMQ Management API.
func CreateExchange(args ManagementArgs, exchange, exchangeType string) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	body, _ := json.Marshal(map[string]any{
		"type":    exchangeType,
		"durable": true,
	})
	return backends.MgmtPut(base+fmt.Sprintf("/exchanges/%%2F/%s", url.PathEscape(exchange)), body, args.User, args.Password)
}

// DeleteExchange deletes an exchange via the RabbitMQ Management API.
func DeleteExchange(args ManagementArgs, exchange string) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	_, err = backends.MgmtDelete(base+fmt.Sprintf("/exchanges/%%2F/%s", url.PathEscape(exchange)), args.User, args.Password)
	return err
}

// BindQueue binds a queue to an exchange via the RabbitMQ Management API.
func BindQueue(args ManagementArgs, queue, exchange, routingKey string) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	body, _ := json.Marshal(map[string]any{
		"routing_key": routingKey,
	})
	_, err = backends.MgmtPost(base+fmt.Sprintf("/bindings/%%2F/e/%s/q/%s", url.PathEscape(exchange), url.PathEscape(queue)), body, args.User, args.Password)
	return err
}

// UnbindQueue removes a binding between a queue and an exchange via the
// RabbitMQ Management API.
func UnbindQueue(args ManagementArgs, queue, exchange, routingKey string) error {
	base, err := managementURL(args.Server)
	if err != nil {
		return err
	}

	propKey := routingKey
	if propKey == "" {
		propKey = "~"
	}
	_, err = backends.MgmtDelete(base+fmt.Sprintf("/bindings/%%2F/e/%s/q/%s/%s", url.PathEscape(exchange), url.PathEscape(queue), url.PathEscape(propKey)), args.User, args.Password)
	return err
}

// ListExchanges lists all exchanges and their bindings via the RabbitMQ
// Management API. Each exchange is returned as an ObjectNode; if the exchange
// has bindings, they appear as Children with the bound queue name and routing
// key.
func ListExchanges(args ManagementArgs) ([]backends.ObjectNode, error) {
	base, err := managementURL(args.Server)
	if err != nil {
		return nil, err
	}

	// Fetch exchanges.
	body, err := backends.MgmtGet(base+"/exchanges/%2F", args.User, args.Password)
	if err != nil {
		return nil, err
	}

	var rawExchanges []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &rawExchanges); err != nil {
		return nil, fmt.Errorf("failed to parse exchange list: %w", err)
	}

	// Fetch all bindings (source → destination).
	bindBody, err := backends.MgmtGet(base+"/bindings/%2F", args.User, args.Password)
	if err != nil {
		return nil, err
	}

	var rawBindings []struct {
		Source          string `json:"source"`
		Destination     string `json:"destination"`
		DestinationType string `json:"destination_type"`
		RoutingKey      string `json:"routing_key"`
	}
	if err := json.Unmarshal(bindBody, &rawBindings); err != nil {
		return nil, fmt.Errorf("failed to parse bindings: %w", err)
	}

	// Group bindings by source exchange.
	bindMap := make(map[string][]backends.ObjectNode)
	for _, b := range rawBindings {
		if b.Source == "" {
			continue // default exchange binding
		}
		child := backends.ObjectNode{
			Name: b.Destination,
			Kind: b.DestinationType,
		}
		if b.RoutingKey != "" {
			child.Kind = fmt.Sprintf("%s key=%s", b.DestinationType, b.RoutingKey)
		}
		bindMap[b.Source] = append(bindMap[b.Source], child)
	}

	var exchanges []backends.ObjectNode
	for _, e := range rawExchanges {
		if e.Name == "" {
			continue // skip the default exchange
		}
		node := backends.ObjectNode{
			Name:     e.Name,
			Kind:     e.Type,
			Children: bindMap[e.Name],
		}
		exchanges = append(exchanges, node)
	}

	return exchanges, nil
}

// GetQueueStats returns detailed statistics for a queue
func GetQueueStats(args ManagementArgs, queue string) (*QueueStats, error) {
	base, err := managementURL(args.Server)
	if err != nil {
		return nil, err
	}

	body, err := backends.MgmtGet(base+fmt.Sprintf("/queues/%%2F/%s", url.PathEscape(queue)), args.User, args.Password)
	if err != nil {
		return nil, err
	}

	var raw struct {
		Name        string `json:"name"`
		Messages    int64  `json:"messages"`
		Consumers   int    `json:"consumers"`
		MessageStat struct {
			Publish    int64 `json:"publish"`
			DeliverGet int64 `json:"deliver_get"`
		} `json:"message_stats"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse queue stats: %w", err)
	}

	return &QueueStats{
		Name:          raw.Name,
		MessageCount:  raw.Messages,
		ConsumerCount: raw.Consumers,
		EnqueueCount:  raw.MessageStat.Publish,
		DequeueCount:  raw.MessageStat.DeliverGet,
	}, nil
}

// ---------- Non-destructive peek via Management API ----------

// mgmtMessage mirrors the JSON shape of one entry returned by
// POST /api/queues/%2F/{queue}/get.
type mgmtMessage struct {
	Payload         string `json:"payload"`
	PayloadEncoding string `json:"payload_encoding"`
	Properties      struct {
		MessageID     string         `json:"message_id"`
		CorrelationID string         `json:"correlation_id"`
		ReplyTo       string         `json:"reply_to"`
		ContentType   string         `json:"content_type"`
		Priority      *uint8         `json:"priority"` // absent when the publisher set none
		Headers       map[string]any `json:"headers"`
	} `json:"properties"`
}

// peekQueueMessages fetches up to count messages from the named queue using the
// RabbitMQ Management API with ackmode=ack_requeue_true (non-destructive peek).
// The queue address may use the AMQP 1.0 v2 prefix "/queues/<name>".
func peekQueueMessages(args ManagementArgs, queueAddr string, count int) ([]backends.Message, error) {
	name := strings.TrimPrefix(queueAddr, "/queues/")
	base, err := managementURL(args.Server)
	if err != nil {
		return nil, err
	}
	reqBody := []byte(fmt.Sprintf(
		`{"count":%d,"ackmode":"ack_requeue_true","encoding":"auto","truncate":50000}`, count,
	))
	respBody, err := backends.MgmtPost(base+fmt.Sprintf("/queues/%%2F/%s/get", url.PathEscape(name)), reqBody, args.User, args.Password)
	if err != nil {
		return nil, err
	}
	var raw []mgmtMessage
	if err := json.Unmarshal(respBody, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse messages: %w", err)
	}
	msgs := make([]backends.Message, 0, len(raw))
	for _, m := range raw {
		data := []byte(m.Payload)
		if m.PayloadEncoding == "base64" {
			if dec, err2 := base64.StdEncoding.DecodeString(m.Payload); err2 == nil {
				data = dec
			}
		}
		props := make(map[string]any, len(m.Properties.Headers))
		maps.Copy(props, m.Properties.Headers)
		msg := backends.Message{
			Data:          data,
			MessageID:     m.Properties.MessageID,
			CorrelationID: m.Properties.CorrelationID,
			ReplyTo:       m.Properties.ReplyTo,
			ContentType:   m.Properties.ContentType,
			Properties:    props,
		}
		if m.Properties.Priority != nil {
			p := int(*m.Properties.Priority)
			msg.Priority = &p
		}
		msgs = append(msgs, msg)
	}
	return msgs, nil
}

// mgmtBrowser iterates over a pre-fetched slice of messages in memory.
// It implements backends.Browser so it can be returned from QueueAdapter.Browse.
type mgmtBrowser struct {
	messages []backends.Message
	idx      int
}

func (b *mgmtBrowser) Next(ctx context.Context) (*backends.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.idx >= len(b.messages) {
		return nil, backends.ErrNoMessageAvailable
	}
	msg := b.messages[b.idx]
	b.idx++
	return &msg, nil
}

func (b *mgmtBrowser) Close() error { return nil }
