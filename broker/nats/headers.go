//go:build nats

package nats

import (
	"strings"

	natsclient "github.com/nats-io/nats.go"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/makibytes/xmc/log"
)

// validHeaderKey mirrors nats.go's own header-key check (ADR-4: printable
// ASCII 33..126, minus a few forbidden separators). nats.go fails the whole
// publish with ErrBadHeaderMsg when ANY key is invalid, so one odd property
// name on a relayed message (an AMQP property "x y", a Kafka header "a:b")
// would abort a bridge. Keep this at least as strict as the library.
func validHeaderKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c < 33 || c > 126 || strings.IndexByte("\"()/,:;<=>?@[\\]{}", c) >= 0 {
			return false
		}
	}
	return true
}

// setProperties stores application properties as NATS headers. Properties whose
// name NATS cannot carry are skipped with a verbose-mode notice instead of
// failing the send, so the rest of the message still gets through.
func setProperties(h natsclient.Header, props map[string]any) {
	for k, v := range backends.StringifyProps(props) {
		if !validHeaderKey(k) {
			log.Verbose("⚠️  property %q is not a valid NATS header name, dropped", k)
			continue
		}
		h.Set(k, v)
	}
}
