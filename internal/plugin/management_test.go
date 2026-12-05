package plugin

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"

	"cpa-credential-opencode/internal/config"
)

// fork-requirement: OCODE-04
// fork-requirement: OCODE-05

func TestManagementRegistrationIncludesQuotaResource(t *testing.T) {
	m := NewManager(nil)
	t.Cleanup(func() { mustHandle(t, m, pluginabi.MethodPluginShutdown, nil) })
	var got struct {
		Routes    []struct{ Method, Path string }            `json:"routes"`
		Resources []struct{ Path, Menu, Description string } `json:"resources"`
	}
	decodeResult(t, mustHandle(t, m, pluginabi.MethodManagementRegister, []byte(`{}`)), &got)
	routes := make(map[string]string, len(got.Routes))
	for _, route := range got.Routes {
		routes[route.Path] = route.Method
	}
	if len(got.Routes) != 2 || routes["/plugins/cpa-credential-opencode/quota-usage"] != http.MethodPost ||
		routes["/plugins/cpa-credential-opencode/credentials"] != http.MethodPost {
		t.Fatalf("routes = %+v", got.Routes)
	}
	if len(got.Resources) != 1 || got.Resources[0].Path != "/quota" || got.Resources[0].Menu != "OpenCode Go Quota" {
		t.Fatalf("resources = %+v", got.Resources)
	}
	var registration registrationResult
	decodeResult(t, mustHandle(t, m, pluginabi.MethodPluginRegister, lifecycleRequestBody(testValidYAML)), &registration)
	if registration.Metadata.Name != "cpa-credential-opencode" || !registration.Capabilities.ManagementAPI {
		t.Fatalf("registration identity = %q, management_api = %t", registration.Metadata.Name, registration.Capabilities.ManagementAPI)
	}
}

func TestOpenCodePublishedPluginIdentity(t *testing.T) {
	readRoot := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	module, _, _ := strings.Cut(string(readRoot("go.mod")), "\n")
	if strings.TrimSpace(module) != "module cpa-credential-opencode" {
		t.Errorf("go.mod module = %q", module)
	}
	var workflow struct {
		Env map[string]string `yaml:"env"`
	}
	if err := yaml.Unmarshal(readRoot(".github/workflows/build.yml"), &workflow); err != nil {
		t.Fatal(err)
	}
	if got := workflow.Env["PLUGIN_ID"]; got != "cpa-credential-opencode" {
		t.Errorf("build PLUGIN_ID = %q", got)
	}
	m := NewManager(nil)
	var page pluginapi.ManagementResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodGet, Path: "/v0/resource/plugins/cpa-credential-opencode/quota",
	})), &page)
	const endpoint = "/v0/management/plugins/cpa-credential-opencode/quota-usage"
	bindings := regexp.MustCompile(`(?m)^\s*const endpoint = "([^"\r\n]+)";`).FindAllSubmatch(page.Body, -1)
	if len(bindings) != 1 || string(bindings[0][1]) != endpoint {
		t.Errorf("served quota page endpoint bindings = %q, want %q", bindings, endpoint)
	}
}

func TestLegacyQuotaResourceUsesNativeQuotaProvider(t *testing.T) {
	const key = "legacy-quota-key"
	failQuota := false
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(map[string]any{}), nil
		}
		var req pluginapi.HTTPRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		if req.URL != "https://quota.test/v1/usage" || req.Method != http.MethodGet || req.Headers.Get("Authorization") != "Bearer "+key {
			t.Errorf("unexpected quota request: %+v", req)
		}
		if failQuota {
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusServiceUnavailable}), nil
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{"rolling":{"percent":12,"resetsAt":"2026-10-05T06:00:00Z"},"weekly":{"percent":8},"monthly":{"percent":5}}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	m.cfg = config.Config{BaseURL: "https://quota.test/v1", RequestTimeout: config.DefaultRequestTimeout, APIKeys: []config.APIKey{{Value: key}}}
	id, _ := quotaIdentity(key)
	list, err := m.HandleManagement(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/cpa-credential-opencode/quota-usage",
		Body:   []byte(`{}`),
	})
	if err != nil || list.StatusCode != 0 {
		t.Fatalf("quota list response = %+v err=%v", list, err)
	}
	var listed legacyQuotaList
	if err := json.Unmarshal(list.Body, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Cards) != 1 || listed.Cards[0].KeyID != id || listed.Cards[0].Label != "lega...-key" || listed.Cards[0].Usage != nil {
		t.Fatalf("listed cards = %+v", listed.Cards)
	}
	resp, err := m.HandleManagement(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   "/v0/management/plugins/cpa-credential-opencode/quota-usage",
		Body:   []byte(`{"key_id":"` + id + `"}`),
	})
	if err != nil || resp.StatusCode != 0 {
		t.Fatalf("quota response = %+v err=%v", resp, err)
	}
	var card legacyQuotaCard
	if err := json.Unmarshal(resp.Body, &card); err != nil {
		t.Fatal(err)
	}
	if card.Usage == nil || math.Abs(card.Usage.Rolling.Percent-12) > 1e-9 || math.Abs(card.Usage.Weekly.Percent-8) > 1e-9 || math.Abs(card.Usage.Monthly.Percent-5) > 1e-9 {
		t.Fatalf("usage = %+v", card.Usage)
	}
	resource, err := m.HandleManagement(context.Background(), pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/cpa-credential-opencode/quota",
	})
	if err != nil || resource.StatusCode != 0 || resource.Headers.Get("Content-Type") != "text/html; charset=utf-8" || !strings.Contains(string(resource.Body), "OpenCode Go Quota") {
		t.Fatalf("resource = %+v err=%v", resource, err)
	}
	const quotaURL = "/v0/management/plugins/cpa-credential-opencode/quota-usage"
	var response pluginapi.ManagementResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodPost, Path: quotaURL, Body: []byte(`{"key_id":"unknown-fixture"}`),
	})), &response)
	if calls := len(f.callsOf(pluginabi.MethodHostHTTPDo)); response.StatusCode != http.StatusNotFound || calls != 1 {
		t.Fatalf("unknown key or quota list triggered fetch: status=%d, total calls=%d (want one selected lookup)", response.StatusCode, calls)
	}
	failQuota = true
	decodeResult(t, mustHandle(t, m, pluginabi.MethodManagementHandle, mustJSON(pluginapi.ManagementRequest{
		Method: http.MethodPost, Path: quotaURL, Body: mustJSON(map[string]string{"key_id": id}),
	})), &response)
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("failed native quota lookup: status=%d", response.StatusCode)
	}
}
