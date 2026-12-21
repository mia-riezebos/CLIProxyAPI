package registry

import "testing"

func TestClaudeOpus56BuiltinFollowsOpus55(t *testing.T) {
	opus55 := &ModelInfo{ID: "claude-opus-5-5", DisplayName: "Claude Opus 5.5", ContextLength: 1000000, Thinking: &ThinkingSupport{Levels: []string{"low", "max"}}}

	models := withClaudeBuiltins([]*ModelInfo{opus55})
	if len(models) != 2 || models[1].ID != "claude-opus-5-6" {
		t.Fatalf("models = %+v, want Opus 5.5 then Opus 5.6", models)
	}
	opus56 := models[1]
	if opus56.DisplayName != "Claude Opus 5.6" || opus56.ContextLength != 1000000 || len(opus56.Thinking.Levels) != 2 {
		t.Fatalf("Opus 5.6 = %+v, want Opus 5.5 capabilities under its own name", opus56)
	}
	if opus56.Thinking == opus55.Thinking {
		t.Fatal("Opus 5.6 shares Opus 5.5's thinking settings instead of a copy")
	}

	catalog := &ModelInfo{ID: "claude-opus-5-6", DisplayName: "from catalog"}
	if got := withClaudeBuiltins([]*ModelInfo{opus55, catalog}); len(got) != 2 || got[1] != catalog {
		t.Fatalf("catalog Opus 5.6 entry was replaced: %+v", got)
	}
}

func TestLookupStaticModelInfoFindsClaudeOpus56(t *testing.T) {
	for _, id := range []string{"claude-opus-5-6", "claude-opus-5-6[1m]"} {
		if info := LookupStaticModelInfo(id); info == nil || info.ID != "claude-opus-5-6" {
			t.Errorf("LookupStaticModelInfo(%q) = %+v, want claude-opus-5-6", id, info)
		}
		if info := LookupStaticModelInfoByChannel(id, "claude"); info == nil || info.ID != "claude-opus-5-6" {
			t.Errorf("LookupStaticModelInfoByChannel(%q, \"claude\") = %+v, want claude-opus-5-6", id, info)
		}
	}
}
