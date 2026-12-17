package plugin

import (
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// fork-requirement: OCODE-02
// fork-requirement: OCODE-08

func newRoutingContractManager(t *testing.T, yaml string) (*Manager, *fakeCaller, registrationResult) {
	t.Helper()
	stream := streamResponder(streamScript{upstreamID: "fixture-stream", frames: []string{"data: [DONE]\n\n"}})
	nonStream := upstreamRouter(t, map[string]string{
		"/chat/completions": ccResponseBody,
		"/usage":            `{"usage":{"rolling":{"percent":25}}}`,
	})
	m, f := newTestManager(wrapWithCatalog(testCatalogJSON, func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostHTTPOperationOpen {
			return hostOK(map[string]string{"operation_id": "test-op"}), nil
		}
		if method == pluginabi.MethodHostHTTPDo {
			return nonStream(method, payload)
		}
		return stream(method, payload)
	}))
	t.Cleanup(func() { mustHandle(t, m, pluginabi.MethodPluginShutdown, nil) })
	var reg registrationResult
	decodeResult(t, mustHandle(t, m, pluginabi.MethodPluginRegister, lifecycleRequestBody(yaml)), &reg)
	return m, f, reg
}

func routingInferenceRequest(attributes map[string]string, storage []byte, stream bool) executorRequest {
	return executorRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{
			AuthProvider: "opencode-go", AuthAttributes: attributes, StorageJSON: storage,
			Model: "opencode-go/glm-5.3", SourceFormat: "openai",
			OriginalRequest: []byte(ccRequestBody), Stream: stream,
		},
		StreamID: "downstream-fixture",
	}
}

func assertRoutingCallback(t *testing.T, f *fakeCaller, hostMethod string, before int, verb, url string) {
	t.Helper()
	calls := f.callsOf(hostMethod)
	if len(calls) != before+1 {
		t.Fatalf("%s callbacks = %d, want exactly one new %s request", hostMethod, len(calls)-before, verb)
	}
	wire := decodePayload(t, calls[before])
	if wire["method"] != verb || wire["url"] != url {
		t.Fatalf("%s routed to %v %v, want %s %s", hostMethod, wire["method"], wire["url"], verb, url)
	}
}

func TestCredentialBaseURLConsistentAcrossInferenceAndQuota(t *testing.T) {
	for _, tc := range []struct {
		name, base, inferenceURL, quotaURL string
	}{
		{"credential", "https://credential.test/selected/v1", "https://credential.test/selected/v1/chat/completions", "https://credential.test/selected/v1/usage"},
		{"configured fallback", "", "https://config.test/global/v1/chat/completions", "https://config.test/global/v1/usage"},
		{"reject userinfo", "https://user:synthetic@credential.test/v1", "", ""},
		{"reject empty query", "https://credential.test/v1?", "", ""},
		{"reject empty fragment", "https://credential.test/v1#", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f, _ := newRoutingContractManager(t, "base-url: https://config.test/global/v1\n"+testValidYAML)
			// Both methods consume the selected credential's attributes. The pinned
			// quota ABI has no storage field; auth.parse promotes stored base_url
			// into these attributes for valid records.
			attributes := map[string]string{"api_key": "synthetic-selected", "base_url": tc.base}
			var storage []byte
			if tc.inferenceURL != "" {
				var parsed pluginapi.AuthParseResponse
				decodeResult(t, mustHandle(t, m, pluginabi.MethodAuthParse, mustJSON(pluginapi.AuthParseRequest{
					Provider: "opencode-go", FileName: "Selected.json", RawJSON: mustJSON(map[string]string{
						"type": "opencode-go", "api_key": "synthetic-selected", "base_url": tc.base,
					}),
				})), &parsed)
				if !parsed.Handled {
					t.Fatal("plugin did not parse the selected credential")
				}
				if got := parsed.Auth.Attributes["base_url"]; got != tc.base {
					t.Fatalf("parsed base_url = %q, want %q", got, tc.base)
				}
				attributes, storage = parsed.Auth.Attributes, parsed.Auth.StorageJSON
			}
			for _, flow := range []struct {
				name, method, hostMethod, verb, wantURL string
				body                                    any
			}{
				{"inference", pluginabi.MethodExecutorExecute, pluginabi.MethodHostHTTPDo, http.MethodPost, tc.inferenceURL, routingInferenceRequest(attributes, storage, false)},
				{"streaming inference", pluginabi.MethodExecutorExecuteStream, pluginabi.MethodHostHTTPDoStream, http.MethodPost, tc.inferenceURL, routingInferenceRequest(attributes, storage, true)},
				{"quota", pluginabi.MethodQuotaFetch, pluginabi.MethodHostHTTPDo, http.MethodGet, tc.quotaURL, pluginapi.QuotaFetchRequest{Provider: "opencode-go", Attributes: attributes}},
			} {
				t.Run(flow.name, func(t *testing.T) {
					before := len(f.callsOf(flow.hostMethod))
					httpBefore := len(f.callsOf(pluginabi.MethodHostHTTPDo)) + len(f.callsOf(pluginabi.MethodHostHTTPDoStream))
					env := decodeEnv(t, mustHandle(t, m, flow.method, mustJSON(flow.body)))
					if flow.wantURL == "" {
						httpAfter := len(f.callsOf(pluginabi.MethodHostHTTPDo)) + len(f.callsOf(pluginabi.MethodHostHTTPDoStream))
						if env.OK || env.Error == nil || httpAfter != httpBefore {
							t.Fatalf("%s accepted an invalid base_url or called upstream: %+v", flow.name, env)
						}
						return
					}
					if !env.OK {
						t.Fatalf("%s failed: %+v", flow.name, env.Error)
					}
					assertRoutingCallback(t, f, flow.hostMethod, before, flow.verb, flow.wantURL)
				})
			}
		})
	}
}

func TestOpenCodeEndpointDefaultAndExplicitOverride(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, models, inference, usage string
	}{
		{"default", "", "https://opencode.ai/inference/go/v1/models", "https://opencode.ai/inference/go/v1/chat/completions", "https://opencode.ai/inference/go/v1/usage"},
		{"explicit legacy override", "base-url: https://opencode.ai/zen/go/v1\n", "https://opencode.ai/zen/go/v1/models", "https://opencode.ai/zen/go/v1/chat/completions", "https://opencode.ai/zen/go/v1/usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, f, reg := newRoutingContractManager(t, tc.yaml+testValidYAML)
			var description string
			for _, field := range reg.Metadata.ConfigFields {
				if field.Name == "base-url" {
					description = field.Description
				}
			}
			if description != "Upstream base URL (default: https://opencode.ai/inference/go/v1)." {
				t.Errorf("advertised base-url default = %q", description)
			}
			assertRoutingCallback(t, f, pluginabi.MethodHostHTTPDo, 0, http.MethodGet, tc.models)

			attributes := map[string]string{"api_key": "synthetic-selected"}
			var inference pluginapi.ExecutorResponse
			decodeResult(t, mustHandle(t, m, pluginabi.MethodExecutorExecute, mustJSON(routingInferenceRequest(attributes, nil, false))), &inference)
			assertRoutingCallback(t, f, pluginabi.MethodHostHTTPDo, 1, http.MethodPost, tc.inference)

			var quota pluginapi.QuotaFetchResponse
			decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaFetch, mustJSON(pluginapi.QuotaFetchRequest{Provider: "opencode-go", Attributes: attributes})), &quota)
			assertRoutingCallback(t, f, pluginabi.MethodHostHTTPDo, 2, http.MethodGet, tc.usage)
		})
	}
}
