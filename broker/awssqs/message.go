//go:build aws

package awssqs

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/makibytes/xmc/broker/backends"
)

const (
	// maxMessageAttributes is the hard SQS/SNS limit on attributes per message.
	maxMessageAttributes = 10

	// attrProperties carries all application properties as one JSON object
	// when they cannot be sent as individual attributes (more than the limit
	// allows, names SQS rejects, empty values). Unpacked again on receive.
	attrProperties = "xmc-properties"

	// attrMessageType/messageTypeByte are the Amazon SQS JMS library's own
	// convention for binary bodies: the body is base64 and the type attribute is
	// "byte". Using the same marker interoperates with JMS clients.
	attrMessageType = "JMS_SQSMessageType"
	messageTypeByte = "byte"
)

// reservedAttributes are the attribute names xmc itself reads back on receive.
var reservedAttributes = map[string]bool{
	backends.PropMessageID:     true,
	backends.PropCorrelationID: true,
	backends.PropReplyTo:       true,
	backends.PropContentType:   true,
	attrProperties:             true,
	attrMessageType:            true,
}

// wireMessage is what actually goes out for one message: the text body and the
// unified string map of attributes (metadata plus application properties).
// Both SQS and SNS callers convert from it.
type wireMessage struct {
	Body  string
	Attrs map[string]string
}

// encodeMessage maps a message onto what SQS/SNS can carry. SQS bodies are
// text and a message may have at most 10 attributes with restricted names, so
// two things are done on top of the plain mapping:
//   - a payload that is not valid SQS text is sent base64-encoded and flagged
//     with JMS_SQSMessageType=byte;
//   - when the application properties would exceed the attribute limit, or
//     contain a name or value SQS rejects, they are packed into one JSON
//     attribute (attrProperties) instead of failing the whole send.
func encodeMessage(data []byte, props map[string]any, messageID, correlationID, replyTo, contentType string) wireMessage {
	attrs := make(map[string]string, 6)
	set := func(key, val string) {
		if val != "" {
			attrs[key] = val
		}
	}
	set(backends.PropMessageID, messageID)
	set(backends.PropCorrelationID, correlationID)
	set(backends.PropReplyTo, replyTo)
	set(backends.PropContentType, contentType)

	body := string(data)
	if !isSQSText(data) {
		body = base64.StdEncoding.EncodeToString(data)
		attrs[attrMessageType] = messageTypeByte
	}

	strProps := backends.StringifyProps(props)
	if len(strProps) == 0 {
		return wireMessage{Body: body, Attrs: attrs}
	}
	if len(attrs)+len(strProps) <= maxMessageAttributes && propsFitAsAttributes(strProps, attrs) {
		maps.Copy(attrs, strProps)
		return wireMessage{Body: body, Attrs: attrs}
	}
	packed, err := json.Marshal(strProps)
	if err == nil {
		attrs[attrProperties] = string(packed)
	}
	return wireMessage{Body: body, Attrs: attrs}
}

// propsFitAsAttributes reports whether every property can be sent as its own
// attribute: a legal SQS name, a non-empty value (SQS rejects empty ones), no
// clash with the attributes already set, and a value that is valid SQS text.
func propsFitAsAttributes(props map[string]string, existing map[string]string) bool {
	for k, v := range props {
		if !validAttributeName(k) || v == "" || !isSQSText([]byte(v)) {
			return false
		}
		// A property named like one of our own attributes would be read back as
		// that attribute (e.g. a user "message-id" as the message ID).
		if _, clash := existing[k]; clash || reservedAttributes[k] {
			return false
		}
	}
	return true
}

// validAttributeName implements the SQS naming rules: up to 256 characters of
// [A-Za-z0-9_-] and '.', no leading, trailing or consecutive periods, and no
// "aws."/"amazon." prefix in any casing.
func validAttributeName(name string) bool {
	if name == "" || len(name) > 256 || strings.Contains(name, "..") ||
		strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return false
	}
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "aws.") || strings.HasPrefix(lower, "amazon.") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
		default:
			return false
		}
	}
	return true
}

// isSQSText reports whether data can be a message body or attribute value: valid
// UTF-8 restricted to the XML 1.0 character set SQS accepts
// (#x9 | #xA | #xD | #x20-#xD7FF | #xE000-#xFFFD | #x10000-#x10FFFF).
func isSQSText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, r := range string(data) {
		switch {
		case r == 0x9, r == 0xA, r == 0xD,
			r >= 0x20 && r <= 0xD7FF,
			r >= 0xE000 && r <= 0xFFFD,
			r >= 0x10000 && r <= 0x10FFFF:
		default:
			return false
		}
	}
	return true
}

func sqsAttributes(raw map[string]string) map[string]sqstypes.MessageAttributeValue {
	attrs := make(map[string]sqstypes.MessageAttributeValue, len(raw))
	for k, v := range raw {
		attrs[k] = sqstypes.MessageAttributeValue{
			DataType:    new("String"),
			StringValue: new(v),
		}
	}
	return attrs
}

func snsAttributes(raw map[string]string) map[string]snstypes.MessageAttributeValue {
	attrs := make(map[string]snstypes.MessageAttributeValue, len(raw))
	for k, v := range raw {
		attrs[k] = snstypes.MessageAttributeValue{
			DataType:    new("String"),
			StringValue: new(v),
		}
	}
	return attrs
}

func sqsToBackendMessage(msg sqstypes.Message) *backends.Message {
	result := &backends.Message{
		Data:             []byte(derefStr(msg.Body)),
		Properties:       make(map[string]any),
		InternalMetadata: make(map[string]any),
	}

	if msg.MessageId != nil {
		result.InternalMetadata["sqs-message-id"] = *msg.MessageId
	}
	if msg.ReceiptHandle != nil {
		result.InternalMetadata["receipt-handle"] = *msg.ReceiptHandle
	}

	binaryBody := false
	for k, v := range msg.MessageAttributes {
		val := derefStr(v.StringValue)
		switch k {
		case attrMessageType:
			// Amazon SQS JMS library marker: "byte" means a base64 body.
			binaryBody = val == messageTypeByte
		case attrProperties:
			unpackProperties(val, result.Properties)
		case backends.PropMessageID:
			result.MessageID = val
		case backends.PropCorrelationID:
			result.CorrelationID = val
		case backends.PropReplyTo:
			result.ReplyTo = val
		case backends.PropContentType:
			result.ContentType = val
		default:
			result.Properties[k] = val
		}
	}

	if binaryBody {
		if raw, err := base64.StdEncoding.DecodeString(string(result.Data)); err == nil {
			result.Data = raw
		}
	}
	if ms, err := strconv.ParseInt(msg.Attributes[string(sqstypes.MessageSystemAttributeNameSentTimestamp)], 10, 64); err == nil && ms > 0 {
		result.Timestamp = time.UnixMilli(ms)
	}

	// Back-fill with the SQS-assigned message ID when the sender set none.
	if result.MessageID == "" && msg.MessageId != nil {
		result.MessageID = *msg.MessageId
	}
	// FIFO ordering concept maps back to Key (set on send via -K or
	// --message-group-id); absent on standard queues.
	result.Key = msg.Attributes[string(sqstypes.MessageSystemAttributeNameMessageGroupId)]

	return result
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// unpackProperties restores the properties packed into attrProperties. Entries
// already present (sent as individual attributes) are not overwritten.
func unpackProperties(packed string, into map[string]any) {
	var props map[string]string
	if err := json.Unmarshal([]byte(packed), &props); err != nil {
		into[attrProperties] = packed // not ours: keep it visible rather than lose it
		return
	}
	for k, v := range props {
		if _, exists := into[k]; !exists {
			into[k] = v
		}
	}
}
