package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// Usage text helps with a mistyped command line, not with a runtime failure:
// a broker that is down used to bury its one-line error under 30 lines of flags.
func TestRootCommand_UsageOnlyForCommandLineMistakes(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		sendErr   error
		wantUsage bool
		wantErr   string
	}{
		{"runtime error", []string{"send", "q", "hi"}, errors.New("broker is down"), false, "broker is down"},
		{"unknown flag", []string{"send", "q", "--nope"}, nil, true, "unknown flag"},
		{"missing required flag", []string{"bridge", "q"}, nil, true, `required flag(s) "to" not set`},
		{"missing argument", []string{"send"}, nil, true, "requires at least 1 arg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, _ := newTestRoot(&mockQueueBackend{sendErr: tc.sendErr}, &mockTopicBackend{})
			root := NewRootCommand(spec)
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs(tc.args)

			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
			if got := strings.Contains(out.String(), "Usage:"); got != tc.wantUsage {
				t.Errorf("usage printed = %v, want %v\n%s", got, tc.wantUsage, out.String())
			}
			// main prints the returned error once; cobra must not print it as well.
			if strings.Contains(out.String(), "Error:") {
				t.Errorf("cobra printed the error itself:\n%s", out.String())
			}
		})
	}
}
