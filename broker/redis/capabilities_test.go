//go:build redis

package redis

import (
	"testing"

	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports.
func TestRedis_ReportsDeclaredCapabilities(t *testing.T) {
	fields := buildFields([]byte("x"), nil, "m1", "", "", "", "partition-key")
	got := backends.PopulatedFields(streamToMessage("1700000123456-0", fields))
	if got != backends.CapsRedis.Reports {
		t.Errorf("adapter reports %q, CapsRedis.Reports declares %q", got, backends.CapsRedis.Reports)
	}
}
