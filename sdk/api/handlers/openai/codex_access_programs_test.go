package openai

import (
	"slices"
	"testing"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestApplyCodexAccessPrograms(t *testing.T) {
	template := coreauth.CodexAccessPrograms{Cyber: []string{"standard"}, DaybreakAvailability: "unavailable_for_model"}
	upstream := map[string]coreauth.CodexAccessPrograms{
		"gpt-daybreak": {Cyber: []string{"standard", "daybreak_blue", "daybreak_red"}, DaybreakAvailability: "available"},
		"gpt-standard": {Cyber: []string{"standard"}, DaybreakAvailability: "enrollment_required"},
	}
	lookup := func(model string) (coreauth.CodexAccessPrograms, bool) {
		programs, ok := upstream[model]
		return programs, ok
	}
	catalog := func() map[string]any {
		return map[string]any{"models": []map[string]any{
			{"slug": "gpt-daybreak", "available_access_programs": template},
			{"slug": "gpt-standard", "available_access_programs": template},
			{"slug": "gpt-unreported", "available_access_programs": template},
		}}
	}
	programsOf := func(catalog map[string]any, i int) coreauth.CodexAccessPrograms {
		return catalog["models"].([]map[string]any)[i]["available_access_programs"].(coreauth.CodexAccessPrograms)
	}

	allowed := catalog()
	applyCodexAccessPrograms(allowed, lookup, true)
	if got := programsOf(allowed, 0); !slices.Equal(got.Cyber, upstream["gpt-daybreak"].Cyber) || got.DaybreakAvailability != "available" {
		t.Fatalf("daybreak key: gpt-daybreak = %+v, want upstream programs", got)
	}
	if got := programsOf(allowed, 1); got.DaybreakAvailability != "enrollment_required" {
		t.Fatalf("daybreak key: gpt-standard = %+v, want upstream programs", got)
	}
	if got, listed := allowed["models"].([]map[string]any)[2]["available_access_programs"]; listed {
		t.Fatalf("unreported model lists %+v, want no access programs", got)
	}

	denied := catalog()
	applyCodexAccessPrograms(denied, lookup, false)
	if got := programsOf(denied, 0); !slices.Equal(got.Cyber, []string{"standard"}) || got.DaybreakAvailability != "enrollment_required" {
		t.Fatalf("daybreak: false: gpt-daybreak = %+v, want standard only", got)
	}
	if !slices.Contains(upstream["gpt-daybreak"].Cyber, "daybreak_blue") {
		t.Fatal("filtering a key's catalog changed the upstream programs")
	}
}
