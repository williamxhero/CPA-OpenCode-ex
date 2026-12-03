package plugin

import (
	"net/http"
	"slices"
	"testing"

	"cpa-credential-opencode/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fork-requirement: OCODE-07

func TestQuotaInvocationCallbackContextIsForwarded(t *testing.T) {
	for _, tc := range []struct{ name, id string }{
		{"scoped", "issued-quota-operation"}, {"unscoped", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f := newTestManager(func(_ string, _ []byte) ([]byte, error) {
				return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{"rolling":{"percent":42}}}`)}), nil
			})
			m.cfg = config.Config{BaseURL: "https://quota.test/v1"}
			request := mustJSON(map[string]any{
				"provider": "opencode-go", "attributes": map[string]string{"api_key": "selected-synthetic"}, "host_callback_id": tc.id,
			})
			var response pluginapi.QuotaFetchResponse
			decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaFetch, request), &response)
			assertRoutingCallback(t, f, pluginabi.MethodHostHTTPDo, 0, http.MethodGet, "https://quota.test/v1/usage")
			wire := lastWire(t, f, pluginabi.MethodHostHTTPDo)
			field, found := wire["host_callback_id"]
			if (tc.id == "" && found) || (tc.id != "" && field != tc.id) {
				t.Errorf("HTTP callback scope = %v (present=%t), want %q, omitted if empty", field, found, tc.id)
			}
		})
	}
}

func TestQuotaDescribeKeepsLegacyAndScopedCapabilities(t *testing.T) {
	m := NewManager(nil)
	raw := mustHandle(t, m, pluginabi.MethodQuotaDescribe, []byte(`{}`))
	var old pluginapi.QuotaDescribeResponse
	decodeResult(t, raw, &old)
	if !slices.Equal(old.SupportedProviders, []string{"opencode-go"}) || old.DisplayName != "OpenCode Go" {
		t.Fatalf("legacy quota capability changed: %+v", old)
	}
	var scoped struct {
		Quota     bool   `json:"scoped_http"`
		Inference bool   `json:"inference_scoped_http"`
		Default   string `json:"default_quota_base_url"`
	}
	decodeResult(t, raw, &scoped)
	if !scoped.Quota || !scoped.Inference || scoped.Default != "https://opencode.ai/inference/go/v1" {
		t.Fatalf("additive scoped capabilities = %+v", scoped)
	}
}
