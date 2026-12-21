package auth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

const daybreakTestModel = "gpt-daybreak-test"

// Fixture catalogs, shaped like GET backend-api/codex/models for an enrolled and a
// standard-only ChatGPT account.
var daybreakTestCatalogs = map[string]string{
	"enrolled": `{"models":[{"slug":"` + daybreakTestModel + `","available_access_programs":{"cyber":["standard","daybreak_blue"],"daybreak_availability":"available"}}]}`,
	"standard": `{"models":[{"slug":"` + daybreakTestModel + `","available_access_programs":{"cyber":["standard"],"daybreak_availability":"enrollment_required"}}]}`,
	"empty":    `{"models":[{"slug":"` + daybreakTestModel + `","available_access_programs":{"cyber":[]}}]}`,
}

// daybreakFixtureExecutor answers catalog polls per account and records which account
// served each request.
type daybreakFixtureExecutor struct {
	mu     sync.Mutex
	served []string
	urls   []string
}

func (e *daybreakFixtureExecutor) Identifier() string { return "codex" }
func (e *daybreakFixtureExecutor) Execute(_ context.Context, auth *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.served = append(e.served, auth.ID)
	return cliproxyexecutor.Response{Payload: []byte(`{}`)}, nil
}
func (e *daybreakFixtureExecutor) ExecuteStream(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	return nil, errors.New("not implemented")
}
func (e *daybreakFixtureExecutor) CountTokens(context.Context, *Auth, cliproxyexecutor.Request, cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{}, errors.New("not implemented")
}
func (e *daybreakFixtureExecutor) Refresh(_ context.Context, auth *Auth) (*Auth, error) {
	return auth, nil
}
func (e *daybreakFixtureExecutor) HttpRequest(_ context.Context, auth *Auth, req *http.Request) (*http.Response, error) {
	e.mu.Lock()
	e.urls = append(e.urls, req.URL.String())
	e.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(daybreakTestCatalogs[auth.ID]))}, nil
}

// newDaybreakManager registers one Codex account per id, polls their catalogs, and gives
// sk-friend a policy with the given daybreak setting.
func newDaybreakManager(t *testing.T, daybreak bool, ids ...string) (*Manager, *daybreakFixtureExecutor) {
	t.Helper()
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{SDKConfig: internalconfig.SDKConfig{
		APIKeys:     []string{"sk-friend", "sk-open"},
		KeyPolicies: []internalconfig.KeyPolicy{{Key: "sk-friend", Daybreak: daybreak}},
	}})
	executor := &daybreakFixtureExecutor{}
	m.RegisterExecutor(executor)
	reg := registry.GetGlobalRegistry()
	for _, id := range ids {
		if _, err := m.Register(context.Background(), &Auth{ID: id, Provider: "codex", Status: StatusActive, Metadata: map[string]any{"account_id": "acct-" + id}}); err != nil {
			t.Fatal(err)
		}
		reg.RegisterClient(id, "codex", []*registry.ModelInfo{{ID: daybreakTestModel}})
		t.Cleanup(func() { reg.UnregisterClient(id) })
		m.RefreshSchedulerEntry(id)
	}
	m.pollCodexAccessPrograms(context.Background())
	return m, executor
}

func daybreakRequest(program string) cliproxyexecutor.Request {
	return cliproxyexecutor.Request{Model: daybreakTestModel, Payload: []byte(`{"model":"` + daybreakTestModel + `","access_programs":{"cyber":"` + program + `"}}`)}
}

// responsesOpts is a Responses request from Codex itself.
var responsesOpts = cliproxyexecutor.Options{SourceFormat: "openai-response", Headers: http.Header{"User-Agent": {"codex_cli_rs/0.179.0"}}}

func TestDaybreakOnlyFromCodex(t *testing.T) {
	m, executor := newDaybreakManager(t, false, "enrolled")
	other := cliproxyexecutor.Options{SourceFormat: "openai-response", Headers: http.Header{"User-Agent": {"pi/1.0"}}}
	_, err := m.Execute(context.Background(), []string{"codex"}, daybreakRequest("daybreak_blue"), other)
	var refusal *KeyPolicyError
	if !errors.As(err, &refusal) || refusal.StatusCode() != http.StatusForbidden || refusal.Code != DaybreakRequiresCodex {
		t.Fatalf("Daybreak from another client: error = %v, want 403 %s", err, DaybreakRequiresCodex)
	}
	if _, err := m.Execute(context.Background(), []string{"codex"}, daybreakRequest("standard"), other); err != nil {
		t.Fatalf("standard access from another client: %v", err)
	}
	if len(executor.served) != 1 {
		t.Fatalf("served %v, want only the standard request", executor.served)
	}

	vscode := cliproxyexecutor.Options{SourceFormat: "openai-response", Headers: http.Header{"User-Agent": {"codex_vscode/0.179.0 (Mac OS 26.1; arm64) vscode/1.110"}}}
	if _, err := m.Execute(context.Background(), []string{"codex"}, daybreakRequest("daybreak_blue"), vscode); err != nil {
		t.Fatalf("Daybreak from Codex for VS Code: %v", err)
	}
}

func TestDaybreakRequestsReachOnlyEnrolledAccounts(t *testing.T) {
	m, executor := newDaybreakManager(t, false, "enrolled", "standard")
	if len(executor.urls) != 2 || !strings.HasPrefix(executor.urls[0], codexAccessProgramsURL+"?client_version=") {
		t.Fatalf("catalog polls = %v", executor.urls)
	}
	for range 6 {
		if _, err := m.Execute(context.Background(), []string{"codex"}, daybreakRequest("daybreak_blue"), responsesOpts); err != nil {
			t.Fatalf("daybreak request: %v", err)
		}
	}
	if slices.Contains(executor.served, "standard") {
		t.Fatalf("a Daybreak request reached the standard-only account: %v", executor.served)
	}

	executor.served = nil
	for range 6 {
		if _, err := m.Execute(context.Background(), []string{"codex"}, daybreakRequest("standard"), responsesOpts); err != nil {
			t.Fatalf("standard request: %v", err)
		}
	}
	if !slices.Contains(executor.served, "standard") || !slices.Contains(executor.served, "enrolled") {
		t.Fatalf("standard requests should use every account, served %v", executor.served)
	}
}

func TestDaybreakRequestWithoutEnrolledAccountIsRefusedLikeTheBackend(t *testing.T) {
	m, executor := newDaybreakManager(t, false, "standard")
	_, err := m.Execute(context.Background(), []string{"codex"}, daybreakRequest("daybreak_blue"), responsesOpts)
	var refusal *KeyPolicyError
	if !errors.As(err, &refusal) || refusal.StatusCode() != http.StatusForbidden || refusal.Code != accessProgramNotEnabled {
		t.Fatalf("error = %v, want 403 %s", err, accessProgramNotEnabled)
	}
	if len(executor.served) != 0 {
		t.Fatalf("refused request reached %v", executor.served)
	}
}

func TestKeyPolicyDaybreak(t *testing.T) {
	friend := coreusage.WithAPIKey(context.Background(), "sk-friend")
	open := coreusage.WithAPIKey(context.Background(), "sk-open")

	m, executor := newDaybreakManager(t, false, "enrolled")
	_, err := m.Execute(friend, []string{"codex"}, daybreakRequest("daybreak_blue"), responsesOpts)
	var refusal *KeyPolicyError
	if !errors.As(err, &refusal) || refusal.StatusCode() != http.StatusForbidden || refusal.Code != KeyPolicyDaybreakNotAllowed {
		t.Fatalf("daybreak: false: error = %v, want 403 %s", err, KeyPolicyDaybreakNotAllowed)
	}
	if code := ojson.GetBytes(refusal.ResponseBody(), "error.code").String(); code != KeyPolicyDaybreakNotAllowed {
		t.Fatalf("refusal body = %s", refusal.ResponseBody())
	}
	if _, err := m.Execute(friend, []string{"codex"}, daybreakRequest("standard"), responsesOpts); err != nil {
		t.Fatalf("daybreak: false still allows standard: %v", err)
	}
	if _, err := m.Execute(open, []string{"codex"}, daybreakRequest("daybreak_blue"), responsesOpts); err != nil {
		t.Fatalf("a key without a policy keeps Daybreak: %v", err)
	}
	if len(executor.served) != 2 {
		t.Fatalf("served %v, want the standard and the unrestricted request", executor.served)
	}

	m, _ = newDaybreakManager(t, true, "enrolled")
	if _, err := m.Execute(friend, []string{"codex"}, daybreakRequest("daybreak_blue"), responsesOpts); err != nil {
		t.Fatalf("daybreak: true: %v", err)
	}
}

func TestCodexAccessProgramsMergesAccounts(t *testing.T) {
	m, _ := newDaybreakManager(t, false, "enrolled", "standard")
	programs, ok := m.CodexAccessPrograms(daybreakTestModel)
	if !ok || !slices.Equal(programs.Cyber, []string{"standard", "daybreak_blue"}) || programs.DaybreakAvailability != DaybreakAvailable {
		t.Fatalf("merged programs = %+v, %v", programs, ok)
	}

	m, _ = newDaybreakManager(t, false, "standard")
	programs, ok = m.CodexAccessPrograms(daybreakTestModel)
	if !ok || !slices.Equal(programs.Cyber, []string{"standard"}) || programs.DaybreakAvailability != DaybreakEnrollmentRequired {
		t.Fatalf("standard-only programs = %+v, %v", programs, ok)
	}
	if _, ok := m.CodexAccessPrograms("gpt-unlisted"); ok {
		t.Fatal("a model no account lists has programs")
	}

	// Codex rejects a catalog whose cyber list is null, so explicit metadata with no
	// programs must stay an empty array.
	m, _ = newDaybreakManager(t, false, "empty")
	programs, ok = m.CodexAccessPrograms(daybreakTestModel)
	if body, _ := json.Marshal(programs); !ok || !strings.Contains(string(body), `"cyber":[]`) {
		t.Fatalf("empty programs = %s, %v; want cyber []", body, ok)
	}
}

// An account's own alias overrides the global table, as it does for inference.
func TestCodexAccessProgramsUseTheAccountsAlias(t *testing.T) {
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{})
	m.RegisterExecutor(&daybreakFixtureExecutor{})
	m.SetOAuthModelAlias(map[string][]internalconfig.OAuthModelAlias{"codex": {{Name: "gpt-elsewhere", Alias: "fast"}}})
	enrolled := &Auth{ID: "enrolled", Provider: "codex", Status: StatusActive}
	SetOAuthModelAliasesAttribute(enrolled, []internalconfig.OAuthModelAlias{
		{Name: daybreakTestModel, Alias: "fast"},
		// A reasoning preset carries a thinking suffix the catalog slug doesn't.
		{Name: daybreakTestModel + "(high)", Alias: "fast-high"},
	})
	if _, err := m.Register(context.Background(), enrolled); err != nil {
		t.Fatal(err)
	}
	m.pollCodexAccessPrograms(context.Background())

	if accounts := m.codexAccountsOffering("fast", "daybreak_blue"); len(accounts) != 1 {
		t.Fatalf("accounts offering Daybreak for the account's alias = %v, want the enrolled account", accounts)
	}
	if accounts := m.codexAccountsOffering("fast-high", "daybreak_blue"); len(accounts) != 1 {
		t.Fatalf("accounts offering Daybreak for a suffixed alias = %v, want the enrolled account", accounts)
	}
}

func TestCodexAccessProgramsStripTheAccountPrefix(t *testing.T) {
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{})
	m.RegisterExecutor(&daybreakFixtureExecutor{})
	if _, err := m.Register(context.Background(), &Auth{ID: "enrolled", Provider: "codex", Prefix: "work", Status: StatusActive}); err != nil {
		t.Fatal(err)
	}
	m.pollCodexAccessPrograms(context.Background())

	if programs, ok := m.CodexAccessPrograms("work/" + daybreakTestModel); !ok || !slices.Contains(programs.Cyber, "daybreak_blue") {
		t.Fatalf("prefixed model programs = %+v, %v", programs, ok)
	}
	if accounts := m.codexAccountsOffering("work/"+daybreakTestModel, "daybreak_blue"); len(accounts) != 1 {
		t.Fatalf("accounts offering Daybreak for the prefixed model = %v", accounts)
	}
}
