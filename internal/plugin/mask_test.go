package plugin

import (
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fork-requirement: OCODE-03

func TestPublishedCredentialLabelsAndFilenames(t *testing.T) {
	m, f := newTestManager(catalogResponder(true, testCatalogJSON))
	t.Cleanup(func() { mustHandle(t, m, pluginabi.MethodPluginShutdown, nil) })
	var registered registrationResult
	decodeResult(t, mustHandle(t, m, pluginabi.MethodPluginRegister, lifecycleRequestBody(`api-keys:
  - value: abcd0123wxyz
  - value: synthetic-explicit
    name: Personal
`)), &registered)
	saves := f.callsOf(pluginabi.MethodHostAuthSave)
	if len(saves) != 2 {
		t.Fatalf("auth saves = %d, want 2", len(saves))
	}
	for i, want := range []struct{ file, label string }{
		{"OpenCode-Go.json", "abcd...wxyz"}, {"Personal.json", "Personal"},
	} {
		var saved pluginapi.HostAuthSaveRequest
		if err := json.Unmarshal(saves[i].payload, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Name != want.file {
			t.Errorf("auth file = %q, want %q", saved.Name, want.file)
		}
		assertParsedCredentialLabel(t, m, saved.Name, saved.JSON, want.label)
	}
	for _, tc := range []struct{ record, label string }{
		{`{"type":"opencode-go","api_key":"abcdefgh","label":"OpenCode Go 3"}`, "ab...gh"},
		{`{"type":"opencode-go","api_key":"xy"}`, "x...y"},
		{`{"type":"opencode-go","api_key":"z"}`, "..."},
		{`{"type":"opencode-go","api_key":"xy","label":"OpenCode Go Europe"}`, "OpenCode Go Europe"},
	} {
		assertParsedCredentialLabel(t, m, "Imported.json", []byte(tc.record), tc.label)
	}
}

func assertParsedCredentialLabel(t *testing.T, m *Manager, filename string, raw []byte, want string) {
	t.Helper()
	var parsed pluginapi.AuthParseResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodAuthParse, mustJSON(pluginapi.AuthParseRequest{
		Provider: "opencode-go", FileName: filename, RawJSON: raw,
	})), &parsed)
	if !parsed.Handled || parsed.Auth.Label != want {
		t.Errorf("auth label = %q (handled=%t), want %q", parsed.Auth.Label, parsed.Handled, want)
	}
}

// The panel shows a credential's label; without an alias that label is the key
// masked as first4...last4 (the same rule the Qwen plugin uses).
func TestMaskAPIKeyFormat(t *testing.T) {
	cases := map[string]string{
		"":                    "",
		"a":                   "...",
		"ab":                  "a...b",
		"dummy-a":             "d...a",
		"dummy-key":           "du...ey",
		"sk-oc-abc":           "sk...bc",
		"dummy-panel-key":     "dumm...-key",
		"sk-oc-0123456789abc": "sk-o...9abc",
	}
	for in, want := range cases {
		if got := maskAPIKey(in); got != want {
			t.Fatalf("maskAPIKey(%q) = %q, want %q", in, got, want)
		}
	}
	if masked := maskAPIKey("sk-oc-0123456789abcdefghij"); len(masked) > 11 {
		t.Fatalf("mask too long: %q", masked)
	}
}

// A masked label must not leak into the auth file name.
func TestFileNameAliasKeepsKeyOutOfName(t *testing.T) {
	key := "sk-oc-personal-0123456789"
	if got := fileNameAlias(maskAPIKey(key), key); got != "OpenCode Go" {
		t.Fatalf("masked label should use the plugin prefix: %q", got)
	}
	if got := fileNameAlias("Personal", key); got != "Personal" {
		t.Fatalf("alias should name the file: %q", got)
	}
}
