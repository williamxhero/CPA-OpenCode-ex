package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"cpa-credential-opencode/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fork-requirement: OCODE-11

// The live host reports plugin-managed auth records with a path relative to its own
// working directory. The credential route must still create new credentials and still
// detect duplicates instead of failing closed with "cannot inspect credentials".
func TestCredentialRouteToleratesRelativeHostPaths(t *testing.T) {
	dir, err := os.MkdirTemp(".", "relpath-creds-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	existingKey := "sk-oc-existing-dummy"
	id, _ := quotaIdentity(existingKey)
	record, _ := json.Marshal(map[string]string{
		"type": ProviderID, "id": id, "api_key": existingKey, "label": "Existing",
	})
	abs := filepath.Join(absDir, "Existing.json")
	if err := os.WriteFile(abs, record, 0600); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(cwd, abs)
	if err != nil {
		t.Fatalf("cannot build a relative path: %v", err)
	}

	saves := 0
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return hostOK(hostAuthListResponse{Files: []pluginapi.HostAuthFileEntry{
				{Provider: ProviderID, ID: id, Name: "Existing.json", Path: rel},
			}}), nil
		case pluginabi.MethodHostAuthSave:
			saves++
			return hostOK(pluginapi.HostAuthSaveResponse{}), nil
		}
		return hostOK(nil), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	m.cfg = config.Config{BaseURL: config.DefaultBaseURL, AllowHTTP: false}

	// (a) a brand-new key is created even though an existing record has a relative path.
	resp := postCredential(t, m, `{"base_url":"https://example.test/v1","api_key":"brand-new-dummy","name":"Panel"}`)
	if resp.StatusCode != 200 || saves != 1 {
		t.Fatalf("create with a relative host path failed: status=%d saves=%d body=%s", resp.StatusCode, saves, resp.Body)
	}

	// (b) the credential that is already on disk is still rejected as a duplicate.
	resp = postCredential(t, m, `{"base_url":"`+config.DefaultBaseURL+`","api_key":"`+existingKey+`"}`)
	if resp.StatusCode != 409 {
		t.Fatalf("duplicate not detected with a relative host path: status=%d body=%s", resp.StatusCode, resp.Body)
	}
	if saves != 1 {
		t.Fatalf("duplicate was persisted: saves=%d", saves)
	}

	// (c) quota keeps working as well (the legacy card path uses the same listing).
	var listed legacyQuotaList
	resp, err = m.HandleManagement(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodPost, Path: "/v0/management/plugins/cpa-credential-opencode/quota-usage", Body: []byte(`{}`),
	})
	if err != nil || resp.StatusCode != 0 || json.Unmarshal(resp.Body, &listed) != nil || len(listed.Cards) != 1 || listed.Cards[0].KeyID != id {
		t.Fatalf("relative credential missing from quota listing: %s (%v)", resp.Body, err)
	}
}

func TestColdStartRegistersWithMixedHostAuthPaths(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for name, body := range map[string]string{
		"Existing.json": `{"type":"opencode-go","api_key":"synthetic-existing","label":"Existing"}`,
		"Broken.json":   `{`,
	} {
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	entries := []pluginapi.HostAuthFileEntry{
		{Provider: "opencode-go", Name: "Broken.json", Path: filepath.Join(dir, "Broken.json")},
		{Provider: "opencode-go", Name: "Missing.json", Path: "Missing.json"},
		// Without an ID the plugin must inspect the relative file to learn that
		// this configured key already has a host record.
		{Provider: "opencode-go", Name: "Existing.json", Path: "Existing.json"},
	}
	m, f := newTestManager(wrapWithCatalog(testCatalogJSON, func(method string, _ []byte) ([]byte, error) {
		if method == pluginabi.MethodHostAuthList {
			return hostOK(hostAuthListResponse{Files: entries}), nil
		}
		return hostOK(struct{}{}), nil
	}))
	t.Cleanup(func() { mustHandle(t, m, pluginabi.MethodPluginShutdown, nil) })
	var reg registrationResult
	decodeResult(t, mustHandle(t, m, pluginabi.MethodPluginRegister, lifecycleRequestBody("api-keys:\n  - value: synthetic-existing\n  - value: synthetic-new\n    name: Backup\n")), &reg)
	saves := f.callsOf(pluginabi.MethodHostAuthSave)
	if len(saves) != 1 {
		t.Fatalf("cold-start saves = %d, want only the new configured credential", len(saves))
	}
	var saved pluginapi.HostAuthSaveRequest
	var record struct {
		ID     string `json:"id"`
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(saves[0].payload, &saved); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(saved.JSON, &record); err != nil {
		t.Fatal(err)
	}
	if saved.Name != "Backup.json" || record.APIKey != "synthetic-new" || record.ID != "opencode-go-key-c4374d9adc7af8b41fd3e7bde587071301af76b6506bdcdf886d2b251d6f3357" {
		t.Errorf("cold-start saved unexpected name/identity: %q %q", saved.Name, record.ID)
	}
	resp := postCredential(t, m, `{"base_url":"https://panel.test/v1","api_key":"synthetic-panel"}`)
	if resp.StatusCode != http.StatusBadGateway || len(f.callsOf(pluginabi.MethodHostAuthSave)) != 1 {
		t.Fatalf("strict creation did not fail closed: status=%d body=%s", resp.StatusCode, resp.Body)
	}
}
