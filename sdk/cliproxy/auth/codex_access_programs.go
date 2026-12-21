package auth

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	log "github.com/sirupsen/logrus"
)

// Codex access programs (OpenAI's cyber programs). Daybreak is every program but Standard.
const (
	CyberProgramStandard          = "standard"
	DaybreakAvailable             = "available"
	DaybreakEnrollmentRequired    = "enrollment_required"
	codexAccessProgramsURL        = "https://chatgpt.com/backend-api/codex/models"
	codexAccessProgramsLimit      = 8 << 20
	accessProgramNotEnabled       = "access_program_not_enabled"
	codexCatalogClientVersion     = "0.154.0" // the Codex CLI version the executor's User-Agent claims
	codexAccessProgramsOriginator = "codex-tui"
)

// CodexAccessPrograms is a model's available_access_programs entry in the Codex catalog: the
// programs the caller may select explicitly, and whether Daybreak is available to them.
type CodexAccessPrograms struct {
	Cyber                []string `json:"cyber"`
	DaybreakAvailability string   `json:"daybreak_availability,omitempty"`
}

// codexModelAccessPrograms maps upstream model slugs to one account's access programs.
type codexModelAccessPrograms map[string]CodexAccessPrograms

// requestedCyberProgram returns the access_programs.cyber selection in a Responses request
// body, or "" when there is none.
func requestedCyberProgram(payload []byte) string {
	return strings.TrimSpace(ojson.GetBytesNoCopy(payload, "access_programs.cyber").String())
}

// isDaybreakProgram reports whether program is an explicit non-Standard selection.
func isDaybreakProgram(program string) bool {
	return program != "" && program != CyberProgramStandard
}

// pollCodexAccessPrograms fetches each Codex account's own model catalog, the way Codex
// itself learns which access programs its ChatGPT login may use, and keeps every model's
// available_access_programs for that account.
func (m *Manager) pollCodexAccessPrograms(ctx context.Context) {
	for _, auth := range m.List() {
		if auth.Provider != "codex" || auth.Disabled || auth.AuthKind() == AuthKindAPIKey {
			m.codexAccessPrograms.Delete(auth.ID)
			continue
		}
		pollCtx, cancel := context.WithTimeout(ctx, keyQuotaPollTimeout)
		programs, err := m.fetchCodexAccessPrograms(pollCtx, auth)
		cancel()
		if err != nil {
			// Keep the last known programs: a failed poll says nothing about enrollment.
			log.Debugf("codex access programs: poll %s: %v", auth.ID, err)
			continue
		}
		m.codexAccessPrograms.Store(auth.ID, programs)
	}
}

func (m *Manager) fetchCodexAccessPrograms(ctx context.Context, auth *Auth) (codexModelAccessPrograms, error) {
	headers := map[string]string{"Accept": "application/json", "Originator": codexAccessProgramsOriginator}
	if accountID, _ := auth.Metadata["account_id"].(string); accountID != "" {
		headers["Chatgpt-Account-Id"] = accountID
	}
	body, err := m.pollJSONLimit(ctx, auth, http.MethodGet, codexAccessProgramsURL+"?client_version="+codexCatalogClientVersion, nil, headers, codexAccessProgramsLimit)
	if err != nil {
		return nil, err
	}
	return parseCodexAccessPrograms(body)
}

// parseCodexAccessPrograms reads a Codex /models response. Models without
// available_access_programs are left out.
func parseCodexAccessPrograms(body []byte) (codexModelAccessPrograms, error) {
	var catalog struct {
		Models []struct {
			Slug     string               `json:"slug"`
			Programs *CodexAccessPrograms `json:"available_access_programs"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		return nil, fmt.Errorf("decode codex models: %w", err)
	}
	out := make(codexModelAccessPrograms, len(catalog.Models))
	for _, model := range catalog.Models {
		if model.Slug != "" && model.Programs != nil {
			out[model.Slug] = *model.Programs
		}
	}
	return out, nil
}

// codexAccountModel resolves a client-facing model to the slug one Codex account lists, the
// way inference does: strip the account's model prefix, apply the account's own aliases
// before the global alias table, and drop any thinking suffix, which the catalog never
// carries (an alias may add one, e.g. gpt-6.2-sol(high)).
func (m *Manager) codexAccountModel(auth *Auth, model string) string {
	model = m.applyOAuthModelAliasWithResult(auth, rewriteModelForAuth(strings.TrimSpace(model), auth)).UpstreamModel
	if base := thinking.ParseSuffix(model).ModelName; base != "" {
		model = base
	}
	return model
}

// CodexAccessPrograms merges model's access programs across every enabled Codex account:
// a program is offered when any account offers it, and Daybreak is available when any
// account has it. ok is false when no account has reported programs for model.
func (m *Manager) CodexAccessPrograms(model string) (programs CodexAccessPrograms, ok bool) {
	m.eachCodexAccountPrograms(model, func(_ string, account CodexAccessPrograms) {
		ok = true
		if programs.Cyber == nil {
			// An account that reports metadata with no programs still lists []: Codex
			// rejects a catalog whose cyber list is null.
			programs.Cyber = []string{}
		}
		for _, program := range account.Cyber {
			if !slices.Contains(programs.Cyber, program) {
				programs.Cyber = append(programs.Cyber, program)
			}
		}
		if programs.DaybreakAvailability == "" || account.DaybreakAvailability == DaybreakAvailable ||
			(account.DaybreakAvailability == DaybreakEnrollmentRequired && programs.DaybreakAvailability != DaybreakAvailable) {
			programs.DaybreakAvailability = account.DaybreakAvailability
		}
	})
	return programs, ok
}

// codexAccountsOffering returns the IDs of enabled Codex accounts that accept program for
// model.
func (m *Manager) codexAccountsOffering(model, program string) map[string]struct{} {
	accounts := make(map[string]struct{})
	m.eachCodexAccountPrograms(model, func(id string, account CodexAccessPrograms) {
		if slices.Contains(account.Cyber, program) {
			accounts[id] = struct{}{}
		}
	})
	return accounts
}

// eachCodexAccountPrograms calls fn with every enabled Codex account's programs for a
// client-facing model, resolved per account (codexAccountModel).
func (m *Manager) eachCodexAccountPrograms(model string, fn func(id string, programs CodexAccessPrograms)) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for id, auth := range m.auths {
		if auth == nil || auth.Disabled || auth.Provider != "codex" {
			continue
		}
		stored, found := m.codexAccessPrograms.Load(id)
		if !found {
			continue
		}
		upstream := m.codexAccountModel(auth, model)
		if programs, listed := stored.(codexModelAccessPrograms)[upstream]; listed {
			fn(id, programs)
		}
	}
}

// codexOriginators are the official Codex clients' originators (openai/codex
// codex-rs/otel/src/metrics/tags.rs), which lead their User-Agent. IsCodexClientRequest
// misses some of them, such as the VS Code extension.
var codexOriginators = []string{"codex_cli_rs", "codex-tui", "codex_vscode", "codex_exec", "codex-cli", "codex_sdk_ts", "codex-app-server-sdk"}

// IsDaybreakClientRequest reports whether a request comes from an official Codex client,
// the only clients Daybreak is offered to. It trusts the User-Agent, like native-harness
// routing trusts the API format: it keeps Daybreak inside Codex, not out of a key holder's
// reach. Key policies decide who may use Daybreak at all.
func IsDaybreakClientRequest(ctx context.Context, headers http.Header) bool {
	if IsCodexClientRequest(ctx, headers) {
		return true
	}
	userAgent := strings.ToLower(headerValueFromHTTPHeader(headers, "User-Agent"))
	return slices.ContainsFunc(codexOriginators, func(originator string) bool {
		return userAgent == originator || strings.HasPrefix(userAgent, originator+"/")
	})
}

type daybreakAccountsContextKey struct{}

// restrictToDaybreakAccounts handles a request that selects a non-Standard access program.
// Daybreak is a Codex feature, so it refuses any client but Codex itself (by its
// User-Agent, as IsDaybreakClientRequest detects it) and any key whose policy does not allow
// Daybreak. It keeps only the codex provider and narrows account selection to Codex
// accounts that accept the program. With none, it refuses the request the way the ChatGPT
// backend refuses an account that is not enrolled.
func (m *Manager) restrictToDaybreakAccounts(ctx context.Context, policy *internalconfig.KeyPolicy, providers []string, req cliproxyexecutor.Request, opts cliproxyexecutor.Options, model, format string) (context.Context, []string, error) {
	program := requestedCyberProgram(req.Payload)
	if !isDaybreakProgram(program) {
		return ctx, providers, nil
	}
	if !IsDaybreakClientRequest(ctx, opts.Headers) {
		return ctx, nil, &KeyPolicyError{Code: DaybreakRequiresCodex, Format: format, status: http.StatusForbidden,
			message: fmt.Sprintf("%s is only available from Codex", program)}
	}
	if policy != nil && !policy.Daybreak {
		return ctx, nil, &KeyPolicyError{Code: KeyPolicyDaybreakNotAllowed, Format: format, status: http.StatusForbidden,
			message: fmt.Sprintf("API key %s may not use Daybreak (%s)", policy.DisplayName(), program)}
	}
	notEnabled := &KeyPolicyError{Code: accessProgramNotEnabled, Format: format, status: http.StatusForbidden,
		message: fmt.Sprintf("%s is not enabled for model %q on any Codex account", program, model)}
	if !slices.Contains(providers, "codex") {
		return ctx, nil, notEnabled
	}
	accounts := m.codexAccountsOffering(model, program)
	if len(accounts) == 0 {
		return ctx, nil, notEnabled
	}
	return context.WithValue(ctx, daybreakAccountsContextKey{}, accounts), []string{"codex"}, nil
}

// daybreakAccountsFromContext returns the accounts a Daybreak request may use, or nil when
// the request is not restricted.
func daybreakAccountsFromContext(ctx context.Context) map[string]struct{} {
	if ctx == nil {
		return nil
	}
	accounts, _ := ctx.Value(daybreakAccountsContextKey{}).(map[string]struct{})
	return accounts
}
