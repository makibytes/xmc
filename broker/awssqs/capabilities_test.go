//go:build aws

package awssqs

import (
	"testing"

	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/makibytes/xmc/broker/backends"
)

// The declared capabilities must match what the adapter really reports.
func TestAWS_ReportsDeclaredCapabilities(t *testing.T) {
	body := "x"
	got := backends.PopulatedFields(sqsToBackendMessage(sqstypes.Message{
		Body: &body,
		Attributes: map[string]string{
			string(sqstypes.MessageSystemAttributeNameSentTimestamp):  "1700000123456",
			string(sqstypes.MessageSystemAttributeNameMessageGroupId): "grp",
		},
	}))
	if got != backends.CapsAWS.Reports {
		t.Errorf("adapter reports %q, CapsAWS.Reports declares %q", got, backends.CapsAWS.Reports)
	}
}
