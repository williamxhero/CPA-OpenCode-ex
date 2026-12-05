package plugin

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

// fork-requirement: OCODE-07

func TestExecutorInvocationForwardsScopedHTTPContext(t *testing.T) {
	for _, flow := range []struct {
		name, method, hostMethod string
		stream                   bool
	}{
		{"http", pluginabi.MethodExecutorExecute, pluginabi.MethodHostHTTPDo, false},
		{"sse", pluginabi.MethodExecutorExecuteStream, pluginabi.MethodHostHTTPDoStream, true},
	} {
		for _, id := range []string{"", "issued-inference-context"} {
			name := flow.name + "/unscoped"
			if id != "" {
				name = flow.name + "/scoped"
			}
			t.Run(name, func(t *testing.T) {
				m, f, _ := newRoutingContractManager(t, testValidYAML)
				req := routingInferenceRequest(map[string]string{"api_key": "synthetic-selected"}, nil, flow.stream)
				req.HostCallbackID = id
				before := len(f.callsOf(flow.hostMethod))
				env := decodeEnv(t, mustHandle(t, m, flow.method, mustJSON(req)))
				if !env.OK {
					t.Fatalf("inference failed: %+v", env.Error)
				}
				calls := f.callsOf(flow.hostMethod)
				if len(calls) != before+1 {
					t.Fatalf("inference made %d outbound callbacks, want 1", len(calls)-before)
				}
				wire := decodePayload(t, calls[before])
				got, present := wire["host_callback_id"]
				if (id == "" && present) || (id != "" && got != id) {
					t.Errorf("HTTP callback scope = %v (present=%t), want %q, omitted if empty", got, present, id)
				}
			})
		}
	}
}
