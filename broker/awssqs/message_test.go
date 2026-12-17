//go:build aws

package awssqs

import (
	"testing"

	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/makibytes/xmc/broker/backends"
)

func TestSQSToBackendMessage_BackfillMessageID(t *testing.T) {
	msg := sqstypes.Message{
		Body:      new("hello"),
		MessageId: new("sqs-assigned-id"),
	}

	result := sqsToBackendMessage(msg)
	if result.MessageID != "sqs-assigned-id" {
		t.Errorf("MessageID: got %q, want back-filled sqs-assigned-id", result.MessageID)
	}
}

func TestSQSToBackendMessage_SenderIDWins(t *testing.T) {
	msg := sqstypes.Message{
		Body:      new("hello"),
		MessageId: new("sqs-assigned-id"),
		MessageAttributes: map[string]sqstypes.MessageAttributeValue{
			backends.PropMessageID: {DataType: new("String"), StringValue: new("explicit-id")},
		},
	}

	result := sqsToBackendMessage(msg)
	if result.MessageID != "explicit-id" {
		t.Errorf("MessageID: got %q, want sender-set explicit-id", result.MessageID)
	}
}

func TestSQSToBackendMessage_GroupIDToKey(t *testing.T) {
	msg := sqstypes.Message{
		Body: new("hello"),
		Attributes: map[string]string{
			string(sqstypes.MessageSystemAttributeNameMessageGroupId): "checkout",
		},
	}

	result := sqsToBackendMessage(msg)
	if result.Key != "checkout" {
		t.Errorf("Key: got %q, want checkout (from MessageGroupId)", result.Key)
	}
}

// roundTrip sends through encodeMessage and reads back through sqsToBackendMessage
// the way SQS would hand the message to a consumer.
func roundTrip(t *testing.T, data []byte, props map[string]any, id, corr, reply, ctype string) (*backends.Message, wireMessage) {
	t.Helper()
	wm := encodeMessage(data, props, id, corr, reply, ctype)
	if len(wm.Attrs) > maxMessageAttributes {
		t.Fatalf("%d attributes exceeds the SQS limit of %d: %v", len(wm.Attrs), maxMessageAttributes, wm.Attrs)
	}
	attrs := sqsAttributes(wm.Attrs)
	return sqsToBackendMessage(sqstypes.Message{Body: &wm.Body, MessageAttributes: attrs}), wm
}

func TestEncodeMessage_FewPropertiesStayIndividualAttributes(t *testing.T) {
	got, wm := roundTrip(t, []byte("hi"), map[string]any{"env": "prod", "n": int64(1000000)}, "m1", "", "", "text/plain")
	if _, packed := wm.Attrs[attrProperties]; packed {
		t.Error("a handful of plain properties must stay individual attributes (filterable by SNS/SQS consumers)")
	}
	if got.Properties["env"] != "prod" || got.Properties["n"] != "1000000" || got.MessageID != "m1" || got.ContentType != "text/plain" {
		t.Errorf("round trip lost data: %+v", got)
	}
}

// 4 metadata attributes + 7 properties = 11 > the SQS limit of 10: the send
// used to fail outright with InvalidParameterValue.
func TestEncodeMessage_TooManyPropertiesArePackedAndRestored(t *testing.T) {
	props := map[string]any{}
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		props[k] = k + "-val"
	}
	got, wm := roundTrip(t, []byte("hi"), props, "m1", "c1", "r1", "text/plain")
	if _, packed := wm.Attrs[attrProperties]; !packed {
		t.Fatal("expected the properties to be packed into one attribute")
	}
	if got.MessageID != "m1" || got.CorrelationID != "c1" || got.ReplyTo != "r1" || got.ContentType != "text/plain" {
		t.Errorf("metadata must stay individual attributes: %+v", got)
	}
	for k, v := range props {
		if got.Properties[k] != v {
			t.Errorf("property %s = %v, want %v", k, got.Properties[k], v)
		}
	}
	if _, leaked := got.Properties[attrProperties]; leaked {
		t.Error("the packing attribute must not leak into Properties")
	}
}

func TestEncodeMessage_UnsendableNamesAndValuesArePacked(t *testing.T) {
	props := map[string]any{"has space": "x", "empty": "", "AWS.reserved": "y", "tab": "a\x01b", "message-id": "user-prop"}
	got, wm := roundTrip(t, []byte("hi"), props, "real-id", "", "", "")
	if _, packed := wm.Attrs[attrProperties]; !packed {
		t.Fatal("expected packing")
	}
	if got.MessageID != "real-id" {
		t.Errorf("a user property named message-id must not replace the real ID, got %q", got.MessageID)
	}
	if got.Properties["message-id"] != "user-prop" || got.Properties["has space"] != "x" || got.Properties["empty"] != "" || got.Properties["tab"] != "a\x01b" {
		t.Errorf("packed properties not restored: %v", got.Properties)
	}
}

func TestEncodeMessage_BinaryBodyRoundTrips(t *testing.T) {
	for name, payload := range map[string][]byte{
		"invalid utf-8":      {0xff, 0xfe, 0x00, 0x01},
		"control characters": []byte("a\x01b"),
		"nul":                []byte("a\x00b"),
	} {
		got, wm := roundTrip(t, payload, nil, "", "", "", "")
		if wm.Attrs[attrMessageType] != messageTypeByte {
			t.Errorf("%s: binary body must be flagged with the JMS byte marker", name)
		}
		if string(got.Data) != string(payload) {
			t.Errorf("%s: payload corrupted: %q", name, got.Data)
		}
		if _, leaked := got.Properties[attrMessageType]; leaked {
			t.Errorf("%s: the type marker must not leak into Properties", name)
		}
	}
}

func TestEncodeMessage_TextBodyIsUntouched(t *testing.T) {
	got, wm := roundTrip(t, []byte("héllo\n\twörld ✓ 🎉"), nil, "", "", "", "")
	if _, marked := wm.Attrs[attrMessageType]; marked || wm.Body != "héllo\n\twörld ✓ 🎉" {
		t.Errorf("valid text must be sent as is: %+v", wm)
	}
	if string(got.Data) != "héllo\n\twörld ✓ 🎉" {
		t.Errorf("payload changed: %q", got.Data)
	}
}

func TestSQSToBackendMessage_SentTimestamp(t *testing.T) {
	got := sqsToBackendMessage(sqstypes.Message{
		Body:       new("x"),
		Attributes: map[string]string{string(sqstypes.MessageSystemAttributeNameSentTimestamp): "1700000123456"},
	})
	if got.Timestamp.UnixMilli() != 1700000123456 {
		t.Errorf("Timestamp = %v, want SentTimestamp", got.Timestamp)
	}
}

func TestValidAttributeName(t *testing.T) {
	for name, want := range map[string]bool{
		"env": true, "a.b-c_d": true, "X1": true,
		"": false, ".a": false, "a.": false, "a..b": false, "has space": false, "a:b": false,
		"AWS.x": false, "aws.x": false, "Amazon.x": false, "awsome": true,
	} {
		if got := validAttributeName(name); got != want {
			t.Errorf("validAttributeName(%q) = %v, want %v", name, got, want)
		}
	}
}
