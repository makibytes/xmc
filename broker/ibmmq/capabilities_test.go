//go:build ibmmq

package ibmmq

import (
	"testing"
	"time"

	"github.com/ibm-messaging/mq-golang/v5/ibmmq"
	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports. The
// message handle is the zero value: property inquiry fails and is skipped, which
// leaves the MQMD fields under test.
func TestIBMMQ_ReportsDeclaredCapabilities(t *testing.T) {
	md := ibmmq.NewMQMD()
	md.Priority = 7
	md.Persistence = int32(ibmmq.MQPER_PERSISTENT)
	md.Expiry = 600 // tenths of a second
	md.PutDateTime = time.Now()

	got := backends.PopulatedFields(convertMQMDToBackendMessage(md, []byte("x"), ibmmq.MQMessageHandle{}, false))
	if got != backends.CapsIBMMQ.Reports {
		t.Errorf("adapter reports %q, CapsIBMMQ.Reports declares %q", got, backends.CapsIBMMQ.Reports)
	}
}
