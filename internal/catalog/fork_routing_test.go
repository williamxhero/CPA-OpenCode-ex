package catalog_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"cpa-credential-opencode/internal/catalog"
	"cpa-credential-opencode/internal/config"
)

// fork-requirement: OCODE-09

// Keep this host fixture and the expected routes independent of the upstream
// compatibility tests, so adopting their table cannot remove the expectations.
type forkCatalogHost struct{}

func (forkCatalogHost) Do(_ context.Context, req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	if req.Method != http.MethodGet || req.URL != "https://catalog.test/v1/models" {
		return pluginapi.HTTPResponse{}, fmt.Errorf("unexpected catalog request: %s %s", req.Method, req.URL)
	}
	return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"data":[
		{"id":"space-bunny-free"},
		{"id":"beam-free"},
		{"id":"iceman-contributor-free"},
		{"id":"muse-spark-1.3-contributor"},
		{"id":"claude-haiku-5-5"},
		{"id":"space-bunny-future"},
		{"id":"beam-future"},
		{"id":"iceman-future"},
		{"id":"muse-spark-future"},
		{"id":"claude-future"},
		{"id":"glm-hint-wins","api":{"responses":{}}},
		{"id":"foreign-hint-only","name":"Foreign Preview","limit":{"context":32000,"output":2048},"modalities":{"input":["text","image"],"output":["text"]},"api":{"messages":{}}},
		{"id":"unrecognized-and-unhinted"}
	]}`)}, nil
}

func TestForkCatalogRoutesThroughPublicSnapshot(t *testing.T) {
	cfg, err := config.Load([]byte("base-url: https://catalog.test/v1\napi-keys:\n  - value: synthetic-key\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := catalog.New(cfg, forkCatalogHost{})
	if err := m.Refresh(context.Background(), "synthetic-key"); err != nil {
		t.Fatal(err)
	}
	want := []struct{ id, protocol, path string }{
		{"space-bunny-free", "chat-completions", "/v1/chat/completions"},
		{"beam-free", "chat-completions", "/v1/chat/completions"},
		{"iceman-contributor-free", "chat-completions", "/v1/chat/completions"},
		{"muse-spark-1.3-contributor", "responses", "/v1/responses"},
		{"claude-haiku-5-5", "messages", "/v1/messages"},
		{"space-bunny-future", "chat-completions", "/v1/chat/completions"},
		{"beam-future", "chat-completions", "/v1/chat/completions"},
		{"iceman-future", "chat-completions", "/v1/chat/completions"},
		{"muse-spark-future", "responses", "/v1/responses"},
		{"claude-future", "messages", "/v1/messages"},
		{"glm-hint-wins", "responses", "/v1/responses"},
		{"foreign-hint-only", "messages", "/v1/messages"},
	}
	for _, tc := range want {
		t.Run(tc.id, func(t *testing.T) {
			got, ok := m.Lookup("opencode-go/" + tc.id)
			if !ok || got.UpstreamID != tc.id || string(got.Protocol) != tc.protocol || got.EndpointPath != tc.path {
				t.Fatalf("lookup %s: got %+v (found=%t), want %s %s", tc.id, got, ok, tc.protocol, tc.path)
			}
		})
	}
	modern, _ := m.Lookup("foreign-hint-only")
	if modern.DisplayName != "Foreign Preview" || modern.ContextLimit != 32000 || modern.OutputLimit != 2048 ||
		!slices.Equal(modern.InputModes, []string{"text", "image"}) || !slices.Equal(modern.OutputModes, []string{"text"}) {
		t.Errorf("modern catalog metadata lost: %+v", modern)
	}
	if got := len(m.Models()); got != len(want) {
		t.Errorf("published models = %d, want %d", got, len(want))
	}
	if _, ok := m.Lookup("unrecognized-and-unhinted"); ok {
		t.Error("unroutable model is still discoverable")
	}
	if got := m.Unsupported(); !slices.Equal(got, []catalog.UnsupportedModel{{UpstreamID: "unrecognized-and-unhinted", Reason: "no route determined"}}) {
		t.Errorf("unsupported diagnostic = %+v", got)
	}
}
