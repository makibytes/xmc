// Package ibmmq implements the IBM MQ broker backend.
package ibmmq

import (
	"encoding/hex"
	"strings"
	"unicode/utf8"
)

// mqIDToString renders an MQ message/correlation ID (a fixed 24-byte field)
// for display. User-set IDs are printable strings padded with trailing NULs
// and round-trip unchanged; broker-generated IDs contain binary bytes and are
// hex-encoded (the full field, matching MQ tooling conventions) so they stay
// valid UTF-8 in normal output and NDJSON records.
//
// This file carries no ibmmq build tag on purpose: it has no cgo dependency,
// so it stays testable without the proprietary MQ client libraries.
func mqIDToString(id []byte) string {
	trimmed := strings.TrimRight(string(id), "\x00")
	if trimmed == "" {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] > 0x7e {
			return hex.EncodeToString(id)
		}
	}
	return trimmed
}

// mqIDLen is the fixed size of the MQMD MsgId/CorrelId fields.
const mqIDLen = 24

// fitMQID returns id shortened to what fits the 24-byte MQMD ID fields (cut on
// a UTF-8 boundary) and whether it had to be shortened. Longer IDs are normal
// on a relay (UUIDs and JMS IDs are 36-40 characters, broker-assigned IDs from
// other brokers such as "topic:0:123456" can be longer still); instead of
// rejecting the message, the sender stores the full value as a message property
// as well (see fullMQID).
func fitMQID(id string) (field string, shortened bool) {
	if len(id) <= mqIDLen {
		return id, false
	}
	cut := mqIDLen
	for cut > 0 && !utf8.RuneStart(id[cut]) {
		cut--
	}
	return id[:cut], true
}

// fullMQID returns the full ID for a message whose MQMD field holds native and
// that carries carried as a property. The property is only trusted when it is
// exactly the value native was shortened from; a user's own property that merely
// shares the reserved name stays an ordinary property (ok is false).
func fullMQID(native, carried string) (id string, ok bool) {
	if len(carried) <= mqIDLen {
		return "", false
	}
	if field, _ := fitMQID(carried); field != native {
		return "", false
	}
	return carried, true
}
