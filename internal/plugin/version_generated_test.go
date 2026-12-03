package plugin

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fork-requirement: OCODE-05
// fork-requirement: OCODE-12
// fork-requirement: OCODE-15

func TestGeneratedVersionMatchesFileAndRegistration(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(data))
	triple := `(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){2}`
	if !regexp.MustCompile(`^` + triple + `\+` + triple + `$`).MatchString(want) {
		t.Fatalf("VERSION = %q, want {source}+{ex}", want)
	}
	if generatedVersion != want {
		t.Errorf("generatedVersion = %q, VERSION file = %q", generatedVersion, want)
	}
	m := NewManager(nil)
	t.Cleanup(func() { mustHandle(t, m, "plugin.shutdown", nil) })
	var reg registrationResult
	decodeResult(t, mustHandle(t, m, "plugin.register", lifecycleRequestBody(testValidYAML)), &reg)
	if reg.Metadata.Version != want {
		t.Errorf("registration version = %q, VERSION file = %q", reg.Metadata.Version, want)
	}
}
