package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Codex sends its Daybreak selection as access_programs and reads the effective program
// back from response.access_programs (codex-rs/codex-api/src/sse/responses.rs). Both must
// survive the proxy on every transport.
const (
	codexDaybreakRequest   = `{"model":"gpt-5.4","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"access_programs":{"cyber":"daybreak_blue"}}`
	codexDaybreakCompleted = `{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","access_programs":{"cyber":"daybreak_blue"},"output":[]}}`
)

func TestCodexExecutorForwardsAccessPrograms(t *testing.T) {
	var upstreamBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		upstreamBody, _ = io.ReadAll(request.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: " + codexDaybreakCompleted + "\n\n"))
	}))
	defer server.Close()

	auth := &cliproxyauth.Auth{Attributes: map[string]string{"base_url": server.URL, "api_key": "test"}}
	req := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(codexDaybreakRequest)}
	opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FromString("openai-response"), ResponseFormat: sdktranslator.FromString("openai-response")}
	for _, stream := range []bool{false, true} {
		upstreamBody = nil
		executor := NewCodexExecutor(&config.Config{})
		var clientPayload []byte
		if stream {
			result, err := executor.ExecuteStream(codexSpawnAgentTestContext(), auth, req, opts)
			if err != nil {
				t.Fatalf("ExecuteStream() error = %v", err)
			}
			for chunk := range result.Chunks {
				clientPayload = append(clientPayload, chunk.Payload...)
			}
		} else {
			response, err := executor.Execute(codexSpawnAgentTestContext(), auth, req, opts)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			clientPayload = response.Payload
		}
		assertCodexAccessPrograms(t, upstreamBody, clientPayload)
	}
}

func TestCodexWebsocketsExecutorForwardsAccessPrograms(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	captured := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		conn, err := upgrader.Upgrade(w, request, nil)
		if err != nil {
			t.Errorf("upgrade websocket: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		captured <- payload
		_ = conn.WriteMessage(websocket.TextMessage, []byte(codexDaybreakCompleted))
	}))
	defer server.Close()

	executor := NewCodexWebsocketsExecutor(&config.Config{})
	const session = "access-programs"
	t.Cleanup(func() { executor.CloseExecutionSession(session) })
	auth := &cliproxyauth.Auth{ID: "codex-test", Attributes: map[string]string{"base_url": server.URL, "api_key": "test"}}
	opts := cliproxyexecutor.Options{
		SourceFormat:   sdktranslator.FromString("openai-response"),
		ResponseFormat: sdktranslator.FromString("openai-response"),
		Metadata:       map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: session},
	}
	result, err := executor.ExecuteStream(codexSpawnAgentTestContext(), auth, cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(codexDaybreakRequest)}, opts)
	if err != nil {
		t.Fatalf("ExecuteStream() error = %v", err)
	}
	var clientPayload []byte
	for chunk := range result.Chunks {
		clientPayload = append(clientPayload, chunk.Payload...)
	}
	assertCodexAccessPrograms(t, <-captured, clientPayload)
}

func assertCodexAccessPrograms(t *testing.T, upstream, client []byte) {
	t.Helper()
	if got := ojson.GetBytes(upstream, "access_programs.cyber").String(); got != "daybreak_blue" {
		t.Fatalf("upstream access_programs.cyber = %q, want daybreak_blue: %s", got, upstream)
	}
	if !strings.Contains(string(client), `"access_programs":{"cyber":"daybreak_blue"}`) {
		t.Fatalf("client response lost access_programs: %s", client)
	}
}
