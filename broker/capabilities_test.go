package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every broker entry file must declare what its flavour does with the optional
// metadata fields; without it the "ignored flag" and "dropped from imported
// records" notes silently never fire for that broker.
func TestEveryBrokerEntryFileDeclaresCapabilities(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), "cmd.NewRootCommand(") {
			continue // stub.go, aidocs.go
		}
		seen++
		if !strings.Contains(string(src), "Capabilities: &backends.Caps") {
			t.Errorf("%s builds a BrokerSpec without `Capabilities: &backends.Caps<Flavour>`", f)
		}
	}
	if seen < 11 {
		t.Errorf("found %d broker entry files, expected one per flavour (11)", seen)
	}
}
