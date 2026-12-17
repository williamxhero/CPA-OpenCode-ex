package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"net/http"
	"testing"
	"time"
)

func TestAggregateChatRequest(t *testing.T) {
	for _, effort := range []string{"", "auto", "low", "high"} {
		t.Run("effort-"+effort, func(t *testing.T) {
			m, f := newStreamManager(t, streamScript{upstreamID: "up", frames: []string{"data: " + `{"type":"response.completed","response":{"id":"r1","status":"completed","model":"gpt-5.6-luna","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}` + "\n\n"}})
			model := "gpt-5.6-luna"
			m.mu.Lock()
			m.cfg.AggregateChatModels = []string{model}
			m.mu.Unlock()
			body := `{"messages":[{"role":"user","content":"hi"}],"max_tokens":1536`
			if effort != "" {
				body += `,"reasoning_effort":"` + effort + `"`
			}
			body += "}"
			raw, err := m.HandleCall(pluginabi.MethodExecutorExecute, execReqBody("opencode-go/"+model, "openai", []byte(body), false))
			if err != nil {
				t.Fatal(err)
			}
			var out pluginapi.ExecutorResponse
			decodeResult(t, raw, &out)
			calls := f.callsOf(pluginabi.MethodHostHTTPDoStream)
			if len(calls) != 1 || len(f.callsOf(pluginabi.MethodHostHTTPStreamClose)) != 1 || !bytes.Contains(out.Payload, []byte("hello")) {
				t.Fatal("expected one streaming send, one close and a single JSON response")
			}
			var req hostHTTPReq
			if json.Unmarshal(calls[0].payload, &req) != nil || !bytes.Contains(req.Body, []byte(`"stream":true`)) || !bytes.Contains(req.Body, []byte(`"max_output_tokens":1536`)) {
				t.Fatalf("wrong upstream mapping %s", req.Body)
			}
			if req.Headers.Get("X-Opencode-Session") == "" {
				t.Fatal("missing session")
			}
			var wire struct{ Reasoning *struct{ Effort string } }
			if json.Unmarshal(req.Body, &wire) != nil {
				t.Fatal("bad body")
			}
			if effort == "" || effort == "auto" {
				if wire.Reasoning != nil {
					t.Fatal("unexpected default")
				}
			} else if wire.Reasoning == nil || wire.Reasoning.Effort != effort {
				t.Fatalf("wrong effort %s", req.Body)
			}
		})
	}
}

// The provider owns the limit. Preserve its accounting even if the reported
// output (including reasoning) exceeds the requested visible budget.
func TestAggregateProviderOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		event, finish    string
		total, reasoning int
	}{
		{"completed", "stop", 8064, 7703}, {"incomplete", "length", 1536, 1536},
	} {
		t.Run(tc.event, func(t *testing.T) {
			output := []any{}
			if tc.finish == "stop" {
				output = append(output, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "ok"}}})
			}
			frame, _ := json.Marshal(map[string]any{"type": "response." + tc.event, "response": map[string]any{
				"id": "test", "model": "gpt-5.6-luna", "status": tc.event, "output": output,
				"usage": map[string]any{"input_tokens": 30, "output_tokens": tc.total, "total_tokens": tc.total + 30, "input_tokens_details": map[string]int{"cached_tokens": 20}, "output_tokens_details": map[string]int{"reasoning_tokens": tc.reasoning}},
			}})
			m, f := newStreamManager(t, streamScript{upstreamID: "up", frames: []string{"data: " + string(frame) + "\n\n"}})
			m.mu.Lock()
			m.cfg.AggregateChatModels = []string{"gpt-5.6-luna"}
			m.mu.Unlock()
			raw, err := m.HandleCall(pluginabi.MethodExecutorExecute, execReqBody("opencode-go/gpt-5.6-luna", "openai", []byte(`{"messages":[{"role":"user","content":"hi"}],"max_tokens":1536,"reasoning_effort":"high"}`), false))
			if err != nil {
				t.Fatal(err)
			}
			var out pluginapi.ExecutorResponse
			decodeResult(t, raw, &out)
			var chat struct {
				Choices []struct {
					Finish string `json:"finish_reason"`
				}
				Usage struct {
					Output  int `json:"completion_tokens"`
					Total   int `json:"total_tokens"`
					Details struct {
						Reasoning int `json:"reasoning_tokens"`
					} `json:"completion_tokens_details"`
					Prompt struct {
						Cached int `json:"cached_tokens"`
					} `json:"prompt_tokens_details"`
				}
			}
			if json.Unmarshal(out.Payload, &chat) != nil || len(chat.Choices) != 1 || chat.Choices[0].Finish != tc.finish || chat.Usage.Output != tc.total || chat.Usage.Total != tc.total+30 || chat.Usage.Details.Reasoning != tc.reasoning || chat.Usage.Prompt.Cached != 20 || len(f.callsOf(pluginabi.MethodHostHTTPDoStream)) != 1 {
				t.Fatalf("incorrect output accounting %s", out.Payload)
			}
		})
	}
}

func TestCancelBeforeResponseHeaders(t *testing.T) {
	started, closed := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), inferenceCallbackContextKey{}, "test"))
	defer cancel()
	b := NewHostBridge(func(method string, _ []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostHTTPOperationOpen:
			return hostOK(map[string]string{"operation_id": "op"}), nil
		case pluginabi.MethodHostHTTPDo:
			close(started)
			<-closed
			return nil, context.Canceled
		case pluginabi.MethodHostHTTPCancel:
			close(closed)
		}
		return hostOK(map[string]any{}), nil
	})
	done := make(chan error, 1)
	go func() { _, err := b.Do(ctx, pluginapi.HTTPRequest{Method: http.MethodPost}); done <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("send blocked")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled operation succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("operation not released")
	}
}
