package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// transientFaultTable is the shared upstream-failure list for CPA-OpenCode-ex
// and CPA-Qwen. Copy this slice verbatim. Every row also requires exactly one
// host-bridge upstream call. The quota row's WantCode and WantRetryAfter are
// this plugin's pre-change credential result; Qwen substitutes only those two
// fields with its own pre-change quota result. A Retry-After on that row must
// not replace the credential hint.
var transientFaultTable = []transientFault{
	{
		Name:              "upstream 502 without Retry-After",
		Kind:              faultHTTP,
		Status:            http.StatusBadGateway,
		Body:              "bad gateway",
		WantStatus:        http.StatusBadGateway,
		WantCode:          "upstream_server_failure",
		WantUpstreamCalls: 1,
	},
	{
		Name:              "upstream 503 with Retry-After 2",
		Kind:              faultHTTP,
		Status:            http.StatusServiceUnavailable,
		RetryAfter:        "2",
		Body:              "unavailable",
		WantStatus:        http.StatusServiceUnavailable,
		WantRetryAfter:    2,
		WantCode:          "upstream_server_failure",
		WantUpstreamCalls: 1,
	},
	{
		Name:                "EOF before first byte",
		Kind:                faultTransport,
		TransportError:      `Post "https://upstream.example/v1/chat/completions": EOF`,
		WantCode:            "timeout_or_network_failure",
		WantTransportSuffix: true,
		WantUpstreamCalls:   1,
	},
	{
		Name:              "in-stream error after first byte",
		Kind:              faultInStream,
		InStreamError:     "in-stream failure",
		WantEmitted:       true,
		WantUpstreamCalls: 1,
	},
	{
		Name:              "one upstream call on failure",
		Kind:              faultHTTP,
		Status:            http.StatusBadGateway,
		Body:              "bad gateway",
		WantStatus:        http.StatusBadGateway,
		WantCode:          "upstream_server_failure",
		WantUpstreamCalls: 1,
	},
	{
		Name:                 "quota 429 credential scoped",
		Kind:                 faultQuota,
		Status:               http.StatusTooManyRequests,
		RetryAfter:           "2",
		WantStatus:           http.StatusTooManyRequests,
		WantRetryAfter:       403200,
		WantCode:             "credential_quota",
		WantCredentialScoped: true,
		WantUpstreamCalls:    1,
	},
}

const (
	faultHTTP      = "http"
	faultTransport = "transport"
	faultInStream  = "instream"
	faultQuota     = "quota"
)

type transientFault struct {
	Name                 string
	Kind                 string
	Status               int
	RetryAfter           string
	Body                 string
	TransportError       string
	InStreamError        string
	WantStatus           int
	WantRetryAfter       int
	WantCode             string
	WantCredentialScoped bool
	WantTransportSuffix  bool
	WantEmitted          bool
	WantUpstreamCalls    int
}

const transientFaultContent = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hel\"}}]}\n\n"

func TestTransientFaultTable(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, fc := range transientFaultTable {
			if fc.Kind == faultInStream && !stream {
				continue
			}
			t.Run(faultRunName(stream, fc.Name), func(t *testing.T) {
				runTransientFault(t, stream, fc)
			})
		}
	}
}

func faultRunName(stream bool, name string) string {
	if stream {
		return "stream/" + name
	}
	return "non-stream/" + name
}

func runTransientFault(t *testing.T, stream bool, fc transientFault) {
	t.Helper()
	f := &fakeCaller{}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall("plugin.shutdown", nil) })
	f.responder = wrapWithCatalog(multiRouteCatalog, transientFaultResponder(fc))
	if _, err := m.HandleCall("plugin.register", lifecycleRequestBody(testValidYAML)); err != nil {
		t.Fatalf("register: %v", err)
	}

	beforeDo := len(f.callsOf(pluginabi.MethodHostHTTPDo))
	beforeStream := len(f.callsOf(pluginabi.MethodHostHTTPDoStream))
	method := "executor.execute"
	request := execReqBody("opencode-go/glm-5.3", "openai", []byte(ccRequestBody), false)
	if stream {
		method = "executor.execute_stream"
		request = execStreamReqBody("opencode-go/glm-5.3", "openai", []byte(ccRequestBody), "down-fault")
	}
	raw, err := m.HandleCall(method, request)
	if err != nil {
		t.Fatal(err)
	}
	if fc.Kind == faultInStream {
		if !m.bridge.WaitForInFlight(5 * time.Second) {
			t.Fatal("in-stream pump did not finish")
		}
	}
	gotDo := len(f.callsOf(pluginabi.MethodHostHTTPDo)) - beforeDo
	gotStream := len(f.callsOf(pluginabi.MethodHostHTTPDoStream)) - beforeStream
	if stream {
		if gotStream != fc.WantUpstreamCalls || gotDo != 0 {
			t.Fatalf("upstream calls do=%d do_stream=%d, want one do_stream", gotDo, gotStream)
		}
	} else if gotDo != fc.WantUpstreamCalls || gotStream != 0 {
		t.Fatalf("upstream calls do=%d do_stream=%d, want one do", gotDo, gotStream)
	}

	if fc.Kind == faultInStream {
		assertInStreamFault(t, f, raw, fc)
		return
	}
	assertPreByteFault(t, raw, fc)
}

func assertPreByteFault(t *testing.T, raw []byte, fc transientFault) {
	t.Helper()
	env := decodeEnv(t, raw)
	if env.OK || env.Error == nil {
		t.Fatalf("expected failure envelope, got %s", raw)
	}
	var detail struct {
		Error struct {
			Code              string `json:"code"`
			Message           string `json:"message"`
			HTTPStatus        int    `json:"http_status"`
			RetryAfterSeconds int    `json:"retry_after_seconds"`
			CredentialScoped  bool   `json:"credential_scoped"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Error.HTTPStatus != fc.WantStatus || env.Error.HTTPStatus != fc.WantStatus {
		t.Fatalf("status = envelope %d detail %d, want %d (%s)", env.Error.HTTPStatus, detail.Error.HTTPStatus, fc.WantStatus, raw)
	}
	if detail.Error.Code != fc.WantCode {
		t.Fatalf("code = %q, want %q", detail.Error.Code, fc.WantCode)
	}
	if detail.Error.CredentialScoped != fc.WantCredentialScoped {
		t.Fatalf("credential_scoped = %t, want %t", detail.Error.CredentialScoped, fc.WantCredentialScoped)
	}
	if detail.Error.RetryAfterSeconds != fc.WantRetryAfter {
		t.Fatalf("retry_after_seconds = %d, want %d", detail.Error.RetryAfterSeconds, fc.WantRetryAfter)
	}
	if fc.WantRetryAfter == 0 && strings.Contains(string(raw), "retry_after_seconds") {
		t.Fatalf("retry_after_seconds must be absent: %s", raw)
	}
	if !fc.WantCredentialScoped && strings.Contains(string(raw), "credential_scoped") {
		t.Fatalf("credential_scoped must be absent: %s", raw)
	}
	if fc.WantStatus == 0 && strings.Contains(string(raw), "http_status") {
		t.Fatalf("http_status must be absent: %s", raw)
	}
	if fc.WantTransportSuffix && !strings.HasSuffix(strings.ToLower(detail.Error.Message), ": eof") {
		t.Fatalf("message = %q, want a transport EOF suffix", detail.Error.Message)
	}
}

func assertInStreamFault(t *testing.T, f *fakeCaller, raw []byte, fc transientFault) {
	t.Helper()
	env := decodeEnv(t, raw)
	if !env.OK {
		t.Fatalf("execute_stream returned a pre-byte failure: %+v", env.Error)
	}
	emits := f.callsOf(pluginabi.MethodHostStreamEmit)
	if !fc.WantEmitted || len(emits) == 0 {
		t.Fatalf("emits = %d, want the first byte delivered", len(emits))
	}
	closes := f.callsOf(pluginabi.MethodHostStreamClose)
	if len(closes) != 1 || !strings.Contains(string(closes[0].payload), fc.InStreamError) {
		t.Fatalf("downstream close = %v, want one error %q", closes, fc.InStreamError)
	}
	if strings.Contains(string(closes[0].payload), "retry_after_seconds") || strings.Contains(string(closes[0].payload), "http_status") {
		t.Fatalf("in-stream close must not be a retryable status envelope: %s", closes[0].payload)
	}
	if got := len(f.callsOf(pluginabi.MethodHostHTTPDoStream)); got != 1 {
		t.Fatalf("do_stream = %d, want 1", got)
	}
}

func transientFaultResponder(fc transientFault) func(string, []byte) ([]byte, error) {
	reads := 0
	body := []byte(fc.Body)
	if fc.Kind == faultQuota {
		body = []byte(goWeeklyLimitMessage)
	}
	headers := http.Header{}
	if fc.RetryAfter != "" {
		headers.Set("Retry-After", fc.RetryAfter)
	}
	return func(method string, _ []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostHTTPDo:
			if fc.Kind == faultTransport {
				return nil, errors.New(fc.TransportError)
			}
			return hostOK(pluginapi.HTTPResponse{StatusCode: fc.Status, Headers: headers, Body: body}), nil
		case pluginabi.MethodHostHTTPDoStream:
			if fc.Kind == faultTransport {
				return nil, errors.New(fc.TransportError)
			}
			status := fc.Status
			if fc.Kind == faultInStream {
				status = http.StatusOK
			}
			return hostOK(hostStreamStartResp{StatusCode: status, Headers: headers, StreamID: "up-fault"}), nil
		case pluginabi.MethodHostHTTPStreamRead:
			if fc.Kind == faultInStream {
				reads++
				if reads == 1 {
					return hostOK(hostStreamReadResp{Payload: []byte(transientFaultContent)}), nil
				}
				return hostOK(hostStreamReadResp{Error: fc.InStreamError, Done: true}), nil
			}
			return hostOK(hostStreamReadResp{Payload: body, Done: true}), nil
		default:
			return hostOK(map[string]any{}), nil
		}
	}
}

func TestRetryAfterParseTable(t *testing.T) {
	now := time.Date(2026, 12, 5, 1, 2, 3, 500000000, time.UTC)
	exactNow := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	cases := []struct {
		name string
		raw  string
		now  time.Time
		want int
	}{
		{name: "seconds", raw: "2", now: now, want: 2},
		{
			name: "http-date future",
			raw:  gmtDate(time.Date(2026, 12, 5, 1, 2, 5, 0, time.UTC)),
			now:  now,
			want: 2,
		},
		{
			name: "http-date future exact",
			raw:  gmtDate(exactNow.Add(2 * time.Second)),
			now:  exactNow,
			want: 2,
		},
		{
			name: "http-date past",
			raw:  gmtDate(time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)),
			now:  now,
			want: 0,
		},
		{name: "zero", raw: "0", now: now, want: 0},
		{name: "negative", raw: "-5", now: now, want: 0},
		{name: "junk", raw: "soon", now: now, want: 0},
		{name: "huge", raw: "9999999999", now: now, want: maxRetryAfterSeconds},
		{
			name: "http-date far future",
			raw:  gmtDate(time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)),
			now:  now,
			want: maxRetryAfterSeconds,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryAfterSeconds(tc.raw, tc.now); got != tc.want {
				t.Fatalf("retryAfterSeconds(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}

	canonical := http.Header{}
	canonical.Set("retry-after", "2")
	if got := positiveRetryAfterSeconds(canonical); got != 2 {
		t.Fatalf("Header.Get seconds = %d, want 2", got)
	}
	nonCanonical := http.Header{"retry-after": []string{"9"}}
	if got := positiveRetryAfterSeconds(nonCanonical); got != 0 {
		t.Fatalf("non-canonical map key = %d, want 0", got)
	}
	past := http.Header{}
	past.Set("Retry-After", "Thu, 01 Jan 1970 00:00:00 GMT")
	if got := positiveRetryAfterSeconds(past); got != 0 {
		t.Fatalf("past HTTP-date = %d, want 0", got)
	}
	future := http.Header{}
	future.Set("Retry-After", gmtDate(time.Now().UTC().Add(2*time.Hour)))
	if got := positiveRetryAfterSeconds(future); got < 7190 || got > 7210 {
		t.Fatalf("future HTTP-date = %d, want about 7200", got)
	}
}

func gmtDate(when time.Time) string {
	return strings.ReplaceAll(when.UTC().Format(http.TimeFormat), "UTC", "GMT")
}

func TestTransientStatusSetForwardsRetryAfter(t *testing.T) {
	statuses := []int{
		http.StatusRequestTimeout,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		520, 521, 522, 523, 524, 525, 526,
	}
	for _, stream := range []bool{false, true} {
		for _, status := range statuses {
			fc := transientFault{
				Name:              "status " + strconv.Itoa(status),
				Kind:              faultHTTP,
				Status:            status,
				RetryAfter:        "2",
				Body:              "unavailable",
				WantStatus:        status,
				WantRetryAfter:    2,
				WantCode:          retryAfterForwardCode(status),
				WantUpstreamCalls: 1,
			}
			t.Run(faultRunName(stream, fc.Name), func(t *testing.T) {
				runTransientFault(t, stream, fc)
			})
		}
		denied := transientFault{
			Name:              "429 does not forward Retry-After",
			Kind:              faultHTTP,
			Status:            http.StatusTooManyRequests,
			RetryAfter:        "2",
			Body:              "slow down",
			WantStatus:        http.StatusTooManyRequests,
			WantRetryAfter:    0,
			WantCode:          "rate_limit",
			WantUpstreamCalls: 1,
		}
		t.Run(faultRunName(stream, denied.Name), func(t *testing.T) {
			runTransientFault(t, stream, denied)
		})
	}
}

func retryAfterForwardCode(status int) string {
	if status >= 500 {
		return "upstream_server_failure"
	}
	return "unsupported_protocol_or_parameter"
}
