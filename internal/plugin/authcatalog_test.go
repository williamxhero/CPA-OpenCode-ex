package plugin

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"cpa-credential-opencode/internal/catalog"
)

func TestSelectedModelCatalogRefresh(t *testing.T) {
	const (
		keyA = "sk-selected-a"
		keyB = "sk-selected-b"
		base = "https://selected.test/v1"
	)
	responses := map[string]string{
		"Bearer " + testKey: testCatalogJSON,
		"Bearer " + keyA:    `{"data":[{"id":"glm-5.4","api":{"chat-completions":{}}},{"id":"gpt-decision","api":{"systemone":{}}}]}`,
		"Bearer " + keyB:    `{"data":[{"id":"step-5","api":{"chat-completions":{}}}]}`,
	}
	caller := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return hostOK(struct{}{}), nil
		}
		var req hostHTTPReq
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		key := req.Headers.Get("Authorization")
		if key == "Bearer "+keyA && (req.HostCallbackID != "callback-a" || req.URL != base+"/models") {
			t.Errorf("selected discovery URL or callback mismatch: %s, %s", req.URL, req.HostCallbackID)
		}
		if key == "Bearer "+keyB && (req.HostCallbackID != "callback-b" || req.URL != "https://opencode.ai/inference/go/v1/models") {
			t.Errorf("default discovery URL or callback mismatch: %s, %s", req.URL, req.HostCallbackID)
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(responses[key])}), nil
	}}
	m := NewManager(NewHostBridge(caller.call))
	reqLifecycle, _ := json.Marshal(lifecycleRequest{ConfigYAML: []byte(testValidYAML)})
	var registration registrationResult
	decodeResult(t, mustHandle(t, m, pluginabi.MethodPluginRegister, reqLifecycle), &registration)
	t.Cleanup(func() { mustHandle(t, m, pluginabi.MethodPluginShutdown, nil) })
	if !registration.Capabilities.SelectedModelRefresh {
		t.Fatal("missing refresh capability")
	}

	attrsA := map[string]string{"api_key": keyA, "base_url": base}
	attrsB := map[string]string{"api_key": keyB}
	callModels := func(id, callback string, attrs map[string]string, ensure, refresh bool) []byte {
		t.Helper()
		req, _ := json.Marshal(struct {
			pluginapi.AuthModelRequest
			Ensure   bool   `json:"ensure"`
			Refresh  bool   `json:"refresh"`
			Callback string `json:"host_callback_id"`
		}{pluginapi.AuthModelRequest{AuthID: id, AuthProvider: ProviderID, Attributes: attrs}, ensure, refresh, callback})
		return mustHandle(t, m, pluginabi.MethodModelForAuth, req)
	}
	assertModels := func(raw []byte, want ...string) {
		t.Helper()
		var response pluginapi.ModelResponse
		decodeResult(t, raw, &response)
		got := make([]string, 0, len(response.Models))
		for _, model := range response.Models {
			got = append(got, model.ID)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("models = %v, want %v", got, want)
		}
	}

	assertModels(callModels("a", "callback-a", attrsA, true, false), "opencode-go/glm-5.4")
	assertModels(callModels("b", "callback-b", attrsB, true, false), "opencode-go/step-5")
	assertModels(callModels("a", "callback-a", attrsA, true, false), "opencode-go/glm-5.4")
	assertModels(callModels("b", "callback-b", attrsB, false, false), "opencode-go/step-5")
	if got := len(caller.callsOf(pluginabi.MethodHostHTTPDo)); got != 3 {
		t.Fatalf("cached Ensure and passive read fetched upstream: %d total requests", got)
	}

	responses["Bearer "+keyA] = `{"data":[{"id":"minimax-m4","api":{"messages":{}}}]}`
	assertModels(callModels("a", "callback-a", attrsA, false, true), "opencode-go/minimax-m4")
	assertModels(callModels("b", "callback-b", attrsB, false, false), "opencode-go/step-5")
	responses["Bearer "+keyA] = `{"data":null}`
	if env := decodeEnv(t, callModels("a", "callback-a", attrsA, false, true)); env.OK {
		t.Fatal("refresh accepted a response without a model list")
	}
	assertModels(callModels("a", "callback-a", attrsA, false, false), "opencode-go/minimax-m4")

	req := executorRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		AuthID: "a", AuthProvider: ProviderID, AuthAttributes: attrsA, Model: "opencode-go/minimax-m4",
	}}
	res, _ := m.resolveExecution(req)
	if res == nil || res.rec.Protocol != catalog.RouteMessages || res.cfg.BaseURL != base {
		t.Fatal("executor did not use selected catalog protocol and endpoint")
	}
	req.Model = "opencode-go/step-5"
	if res, _ := m.resolveExecution(req); res != nil {
		t.Fatal("executor accepted a model from another credential")
	}
	req.AuthAttributes = map[string]string{"api_key": "rotated", "base_url": base}
	req.Model = "opencode-go/minimax-m4"
	if res, _ := m.resolveExecution(req); res != nil {
		t.Fatal("executor reused the old credential catalog after rotation")
	}
}
