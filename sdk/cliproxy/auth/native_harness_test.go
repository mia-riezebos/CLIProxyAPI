package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const nativeHarnessTestModel = "gemini-native-harness-test"

// newNativeHarnessManager serves one model from antigravity and an unrestricted gemini API key.
func newNativeHarnessManager(t *testing.T, harness map[string][]string) (*Manager, map[string]*aliasRoutingExecutor) {
	t.Helper()
	manager := NewManager(nil, nil, nil)
	manager.SetConfig(&internalconfig.Config{Routing: internalconfig.RoutingConfig{NativeHarness: harness}})
	reg := registry.GetGlobalRegistry()
	executors := map[string]*aliasRoutingExecutor{}
	for _, provider := range []string{"antigravity", "gemini"} {
		executors[provider] = &aliasRoutingExecutor{id: provider}
		manager.RegisterExecutor(executors[provider])
		authID := "native-harness-" + provider
		if _, err := manager.Register(context.Background(), &Auth{ID: authID, Provider: provider, Status: StatusActive}); err != nil {
			t.Fatal(err)
		}
		reg.RegisterClient(authID, provider, []*registry.ModelInfo{{ID: nativeHarnessTestModel}})
		t.Cleanup(func() { reg.UnregisterClient(authID) })
		manager.RefreshSchedulerEntry(authID)
	}
	return manager, executors
}

func TestNativeHarnessRefusesBeforeAnyCredential(t *testing.T) {
	manager, executors := newNativeHarnessManager(t, map[string][]string{"antigravity": {"gemini"}})
	req := cliproxyexecutor.Request{Model: nativeHarnessTestModel}
	for _, format := range []sdktranslator.Format{"openai-response", "openai", "claude", ""} {
		opts := cliproxyexecutor.Options{SourceFormat: format}
		_, errExec := manager.Execute(context.Background(), []string{"antigravity"}, req, opts)
		_, errStream := manager.ExecuteStream(context.Background(), []string{"antigravity"}, req, opts)
		_, errCount := manager.ExecuteCount(context.Background(), []string{"antigravity"}, req, opts)
		for _, err := range []error{errExec, errStream, errCount} {
			var refusal *NativeHarnessError
			if !errors.As(err, &refusal) || refusal.StatusCode() != http.StatusForbidden {
				t.Fatalf("format %q: error = %v, want native harness refusal", format, err)
			}
		}
	}
	if calls := executors["antigravity"].ExecuteModels(); len(calls) != 0 {
		t.Fatalf("antigravity served refused requests: %v", calls)
	}
}

func TestNativeHarnessKeepsUnrestrictedProviders(t *testing.T) {
	manager, executors := newNativeHarnessManager(t, map[string][]string{"antigravity": {"gemini"}})
	req := cliproxyexecutor.Request{Model: nativeHarnessTestModel}

	for range 3 {
		_, err := manager.Execute(context.Background(), []string{"antigravity", "gemini"}, req, cliproxyexecutor.Options{SourceFormat: "openai"})
		if err != nil {
			t.Fatalf("mixed providers via openai: %v", err)
		}
	}
	if got := len(executors["gemini"].ExecuteModels()); got != 3 {
		t.Fatalf("gemini API key served %d of 3 requests", got)
	}
	if calls := executors["antigravity"].ExecuteModels(); len(calls) != 0 {
		t.Fatalf("antigravity served a foreign-format request: %v", calls)
	}

	if _, err := manager.Execute(context.Background(), []string{"antigravity"}, req, cliproxyexecutor.Options{SourceFormat: "gemini"}); err != nil {
		t.Fatalf("antigravity via gemini: %v", err)
	}
}

func TestNativeHarnessOffLeavesRoutingUnchanged(t *testing.T) {
	manager, executors := newNativeHarnessManager(t, nil)
	req := cliproxyexecutor.Request{Model: nativeHarnessTestModel}
	if _, err := manager.Execute(context.Background(), []string{"antigravity"}, req, cliproxyexecutor.Options{SourceFormat: "openai-response"}); err != nil {
		t.Fatalf("feature off: %v", err)
	}
	if len(executors["antigravity"].ExecuteModels()) != 1 {
		t.Fatal("feature off: antigravity was not used")
	}
}

func TestNativeHarnessErrorBodyMatchesEndpoint(t *testing.T) {
	for format, want := range map[string]map[string]string{
		"openai-response": {"error.type": "permission_error", "error.code": "native_harness_required"},
		"claude":          {"type": "error", "error.type": "permission_error"},
		"gemini":          {"error.code": "403", "error.status": "PERMISSION_DENIED"},
	} {
		refusal := newNativeHarnessError("gemini-4-neon", "antigravity", format, []string{"gemini"})
		body := string(refusal.ResponseBody())
		for path, value := range want {
			if got := ojson.Get(body, path).String(); got != value {
				t.Errorf("%s: %s = %q, want %q", format, path, got, value)
			}
		}
		const message = `model "gemini-4-neon" is served by antigravity and may only be requested from the Antigravity CLI through the Gemini API`
		if got := ojson.Get(body, "error.message").String(); len(got) < len(message) || got[:len(message)] != message {
			t.Errorf("%s: message = %q", format, got)
		}
	}
}
