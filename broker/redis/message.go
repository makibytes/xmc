//go:build redis

package redis

import (
	"strconv"
	"strings"
	"time"

	"github.com/makibytes/xmc/broker/backends"
)

const (
	fieldData          = "data"
	fieldMessageID     = backends.PropMessageID
	fieldCorrelationID = backends.PropCorrelationID
	fieldReplyTo       = backends.PropReplyTo
	fieldContentType   = backends.PropContentType
	// fieldKey keeps the canonical message Key. A stream has no partitions, so it
	// does not route anything here; it is stored so a Kafka -> Redis -> Kafka
	// relay keeps the key. Collision-free: application properties live under
	// propPrefix.
	fieldKey   = "key"
	propPrefix = "p:"
)

func buildFields(data []byte, props map[string]any, messageID, correlationID, replyTo, contentType, key string) map[string]any {
	fields := map[string]any{
		fieldData: data,
	}
	if messageID != "" {
		fields[fieldMessageID] = messageID
	}
	if correlationID != "" {
		fields[fieldCorrelationID] = correlationID
	}
	if replyTo != "" {
		fields[fieldReplyTo] = replyTo
	}
	if contentType != "" {
		fields[fieldContentType] = contentType
	}
	if key != "" {
		fields[fieldKey] = key
	}
	for k, v := range backends.StringifyProps(props) {
		fields[propPrefix+k] = v
	}
	return fields
}

func streamToMessage(id string, values map[string]any) *backends.Message {
	msg := &backends.Message{
		Properties:       make(map[string]any),
		InternalMetadata: map[string]any{"stream-id": id},
	}

	for k, v := range values {
		s, _ := v.(string)
		switch k {
		case fieldData:
			msg.Data = []byte(s)
		case fieldMessageID:
			msg.MessageID = s
		case fieldCorrelationID:
			msg.CorrelationID = s
		case fieldReplyTo:
			msg.ReplyTo = s
		case fieldContentType:
			msg.ContentType = s
		case fieldKey:
			msg.Key = s
		default:
			if len(k) > len(propPrefix) && k[:len(propPrefix)] == propPrefix {
				msg.Properties[k[len(propPrefix):]] = s
			}
		}
	}

	// Back-fill with the broker-assigned stream entry ID when the sender set
	// none. On a relayed message (move/forward) the original entry ID is
	// stored as a field, so the origin ID wins over the current entry's.
	if msg.MessageID == "" {
		msg.MessageID = id
	}

	msg.Timestamp = entryIDTime(id)

	return msg
}

// entryIDTime extracts the creation time from a stream entry ID, whose first
// part is the server's Unix time in milliseconds ("1700000123456-0"). Zero when
// the ID is not in that form.
func entryIDTime(id string) time.Time {
	ms, _, _ := strings.Cut(id, "-")
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(n)
}
