package auth

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/json"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// executionProviders normalizes the request's candidate providers and applies
// routing.native-harness for the request's inbound format.
func (m *Manager) executionProviders(providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) ([]string, error) {
	normalized := m.normalizeProviders(providers)
	if len(normalized) == 0 {
		return nil, &Error{Code: "provider_not_found", Message: "no provider supplied"}
	}
	model := req.Model
	if requested, _ := opts.Metadata[cliproxyexecutor.RequestedModelMetadataKey].(string); requested != "" {
		model = requested
	}
	return m.restrictProvidersToEntryFormat(normalized, model, opts.SourceFormat.String())
}

// nativeHarnessClients names the client that owns a restricted provider in refusal messages.
var nativeHarnessClients = map[string]string{
	"claude":      "Claude Code",
	"antigravity": "the Antigravity CLI",
	"gemini-cli":  "the Gemini CLI",
}

// entryFormatNames describes inbound API formats in refusal messages.
var entryFormatNames = map[string]string{
	"claude":          "the Claude Messages API (/v1/messages)",
	"gemini":          "the Gemini API (/v1beta/models/{model}:generateContent)",
	"openai":          "the OpenAI Chat Completions API",
	"openai-response": "the OpenAI Responses API",
	"interactions":    "the Gemini Interactions API",
}

// nativeHarnessFormats returns the inbound formats routing.native-harness allows for provider,
// and whether the provider is restricted at all.
func (m *Manager) nativeHarnessFormats(provider string) ([]string, bool) {
	cfg := m.runtimeConfigSnapshot()
	if cfg == nil {
		return nil, false
	}
	provider = canonicalSchedulingProvider(provider)
	for key, formats := range cfg.Routing.NativeHarness {
		if canonicalSchedulingProvider(key) == provider {
			return formats, true
		}
	}
	return nil, false
}

// EntryFormatAllowed reports whether provider may serve a request that arrived in the given
// inbound API format (a translator format such as "claude" or "openai-response").
func (m *Manager) EntryFormatAllowed(provider, format string) bool {
	formats, restricted := m.nativeHarnessFormats(provider)
	if !restricted {
		return true
	}
	format = strings.TrimSpace(format)
	for _, allowed := range formats {
		if format != "" && strings.EqualFold(strings.TrimSpace(allowed), format) {
			return true
		}
	}
	return false
}

// restrictProvidersToEntryFormat drops providers that may not serve requests in format.
// The selector only considers credentials of the providers it is given, so a dropped provider
// is never attempted. When every provider is dropped the request is refused outright.
func (m *Manager) restrictProvidersToEntryFormat(providers []string, model, format string) ([]string, error) {
	allowed := make([]string, 0, len(providers))
	refused := ""
	for _, provider := range providers {
		if m.EntryFormatAllowed(provider, format) {
			allowed = append(allowed, provider)
		} else if refused == "" {
			refused = provider
		}
	}
	if len(allowed) == 0 && refused != "" {
		formats, _ := m.nativeHarnessFormats(refused)
		return nil, newNativeHarnessError(model, refused, format, formats)
	}
	return allowed, nil
}

// NativeHarnessError refuses a request for a model whose providers only accept their own
// client's API format. It is written to the client verbatim, shaped for the inbound endpoint.
type NativeHarnessError struct {
	Model    string
	Provider string
	Format   string
	message  string
}

func newNativeHarnessError(model, provider, format string, allowed []string) *NativeHarnessError {
	client := nativeHarnessClients[provider]
	if client == "" {
		client = "its own client"
	}
	via := make([]string, 0, len(allowed))
	for _, f := range allowed {
		via = append(via, describeEntryFormat(f))
	}
	target := client
	if len(via) > 0 {
		target += " through " + strings.Join(via, " or ")
	}
	message := fmt.Sprintf("model %q is served by %s and may only be requested from %s; this request used %s",
		model, provider, target, describeEntryFormat(format))
	return &NativeHarnessError{Model: model, Provider: provider, Format: format, message: message}
}

func describeEntryFormat(format string) string {
	if name := entryFormatNames[strings.ToLower(strings.TrimSpace(format))]; name != "" {
		return name
	}
	if strings.TrimSpace(format) == "" {
		return "an unidentified API"
	}
	return "the " + format + " API"
}

func (e *NativeHarnessError) Error() string { return e.message }

// StatusCode reports 403 Forbidden.
func (e *NativeHarnessError) StatusCode() int { return http.StatusForbidden }

// DirectResponse makes handlers write ResponseBody unchanged.
func (e *NativeHarnessError) DirectResponse() bool { return true }

// ResponseBody renders the refusal in the inbound endpoint's error shape.
func (e *NativeHarnessError) ResponseBody() []byte {
	var body any
	switch strings.ToLower(e.Format) {
	case "claude":
		body = map[string]any{"type": "error", "error": map[string]any{"type": "permission_error", "message": e.message}}
	case "gemini", "interactions":
		body = map[string]any{"error": map[string]any{"code": http.StatusForbidden, "message": e.message, "status": "PERMISSION_DENIED"}}
	default:
		body = map[string]any{"error": map[string]any{"message": e.message, "type": "permission_error", "code": "native_harness_required"}}
	}
	out, _ := json.Marshal(body)
	return out
}
