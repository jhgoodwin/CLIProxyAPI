package registry

import (
	"reflect"
	"testing"
)

func findCodexFastTestModel(models []*ModelInfo, id string) *ModelInfo {
	for _, model := range models {
		if model != nil && model.ID == id {
			return model
		}
	}
	return nil
}

func TestCodexSolFastPlans(t *testing.T) {
	for _, baseID := range []string{"gpt-6.1-sol", "gpt-6.2-sol"} {
		t.Run(baseID, func(t *testing.T) {
			for _, plan := range []struct {
				name   string
				models func() []*ModelInfo
				want   bool
			}{
				{name: "free", models: GetCodexFreeModels},
				{name: "team", models: GetCodexTeamModels, want: true},
				{name: "plus", models: GetCodexPlusModels, want: true},
				{name: "pro", models: GetCodexProModels, want: true},
			} {
				t.Run(plan.name, func(t *testing.T) {
					models := plan.models()
					base := findCodexFastTestModel(models, baseID)
					fast := findCodexFastTestModel(models, baseID+"-fast")
					if (base != nil) != plan.want || (fast != nil) != plan.want {
						t.Fatalf("base/fast present = %v/%v, want %v", base != nil, fast != nil, plan.want)
					}
					if !plan.want {
						return
					}
					want := cloneModelInfo(base)
					want.ID = baseID + "-fast"
					want.MetadataModelID = base.ID
					want.DisplayName += " Fast"
					if !reflect.DeepEqual(fast, want) {
						t.Fatalf("fast metadata = %#v, want cloned base %#v", fast, want)
					}
					count := 0
					for _, model := range WithCodexBuiltins(models) {
						if model != nil && model.ID == fast.ID {
							count++
						}
					}
					if count != 1 {
						t.Fatalf("repeated builtins produced %d fast entries, want 1", count)
					}
				})
			}
		})
	}
}

func TestWithCodexBuiltinsSolFastRequiresBase(t *testing.T) {
	for _, baseID := range []string{"gpt-6.1-sol", "gpt-6.2-sol"} {
		t.Run(baseID, func(t *testing.T) {
			for _, models := range [][]*ModelInfo{
				nil,
				{nil, {ID: "gpt-6-sol"}, {ID: "gpt-6.3-sol"}},
				{{ID: "gpt-6.1-sol"}},
				{{ID: "gpt-6.2-sol"}},
			} {
				if findCodexFastTestModel(models, baseID) != nil {
					continue
				}
				if fast := findCodexFastTestModel(WithCodexBuiltins(models), baseID+"-fast"); fast != nil {
					t.Fatalf("derived fast model without matching base: %#v", fast)
				}
			}
		})
	}
}

func TestWithCodexBuiltinsSolFastCoexistence(t *testing.T) {
	for _, baseIDs := range [][]string{
		{"gpt-6.1-sol", "gpt-6.2-sol"},
		{"gpt-6.2-sol", "gpt-6.1-sol"},
	} {
		t.Run(baseIDs[0]+"-first", func(t *testing.T) {
			models := []*ModelInfo{nil}
			for i, baseID := range baseIDs {
				models = append(models,
					&ModelInfo{ID: baseID, DisplayName: baseID, ContextLength: 100 + i},
					&ModelInfo{ID: baseID + "-fast", ContextLength: 1},
					&ModelInfo{ID: baseID + "-fast", ContextLength: 2},
				)
			}
			models = WithCodexBuiltins(models)
			for _, baseID := range baseIDs {
				base := findCodexFastTestModel(models, baseID)
				fast := findCodexFastTestModel(models, baseID+"-fast")
				if base == nil || fast == nil || fast.ContextLength != base.ContextLength || fast.MetadataModelID != baseID {
					t.Fatalf("base/fast metadata mismatch: base=%#v fast=%#v", base, fast)
				}
				count := 0
				for _, model := range models {
					if model.ID == fast.ID {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("builtins produced %d entries for %s, want 1", count, fast.ID)
				}
			}
			if again := WithCodexBuiltins(models); !reflect.DeepEqual(again, models) {
				t.Fatalf("repeated builtins changed model definitions: got %#v, want %#v", again, models)
			}
		})
	}
}

func TestWithCodexBuiltinsSolFastMetadataIndependent(t *testing.T) {
	for _, version := range []string{"6.1", "6.2"} {
		t.Run(version, func(t *testing.T) {
			baseID := "gpt-" + version + "-sol"
			fastID := baseID + "-fast"
			webSearch := true
			base := &ModelInfo{
				ID: baseID, DisplayName: "GPT " + version + " Sol", ContextLength: 272000,
				SupportConfigurationUpdate: true,
				SupportedGenerationMethods: []string{"generateContent"},
				SupportedParameters:        []string{"tools"},
				SupportedInputModalities:   []string{"text", "image"},
				SupportedOutputModalities:  []string{"text"},
				Thinking:                   &ThinkingSupport{Levels: []string{"low", "high"}},
				Config:                     &ModelConfig{OverrideHeader: map[string]string{"user-agent": "codex-test"}},
				NativeCapabilities:         &NativeCapabilities{WebSearch: &webSearch},
			}
			original := cloneModelInfo(base)
			models := WithCodexBuiltins([]*ModelInfo{base, {ID: fastID, ContextLength: 1}})
			fast := findCodexFastTestModel(models, fastID)
			want := cloneModelInfo(base)
			want.ID = fastID
			want.MetadataModelID = base.ID
			want.DisplayName += " Fast"
			if !reflect.DeepEqual(fast, want) {
				t.Fatalf("fast metadata = %#v, want cloned current base %#v", fast, want)
			}
			fast.SupportedGenerationMethods[0] = "changed"
			fast.SupportedParameters[0] = "changed"
			fast.SupportedInputModalities[0] = "changed"
			fast.SupportedOutputModalities[0] = "changed"
			fast.Thinking.Levels[0] = "changed"
			fast.Config.OverrideHeader["user-agent"] = "changed"
			*fast.NativeCapabilities.WebSearch = false
			if !reflect.DeepEqual(base, original) {
				t.Fatalf("mutating fast metadata changed base: %#v", base)
			}
			// A refreshed catalog supplies only the base; derive the variant from its new metadata.
			refreshed := cloneModelInfo(base)
			refreshed.ContextLength = 1000000
			refreshed.Config.OverrideHeader["user-agent"] = "refreshed"
			refreshedFast := findCodexFastTestModel(WithCodexBuiltins([]*ModelInfo{refreshed}), fastID)
			if refreshedFast == nil || refreshedFast.ContextLength != 1000000 || refreshedFast.Config.OverrideHeader["user-agent"] != "refreshed" {
				t.Fatalf("fast did not follow refreshed base metadata: %#v", refreshedFast)
			}
		})
	}
}

func TestCodexSolFastStaticLookup(t *testing.T) {
	for _, version := range []string{"6.1", "6.2"} {
		t.Run(version, func(t *testing.T) {
			for name, lookup := range map[string]func(string) *ModelInfo{
				"global": LookupStaticModelInfo,
				"codex":  func(id string) *ModelInfo { return LookupStaticModelInfoByChannel(id, "codex") },
			} {
				t.Run(name, func(t *testing.T) {
					base := lookup("gpt-" + version + "-sol")
					fast := lookup("gpt-" + version + "-sol-fast")
					if base == nil || fast == nil {
						t.Fatal("static lookup must retain both base and fast")
					}
					wantDisplayName := "GPT " + version + " Sol Fast"
					if fast.DisplayName != wantDisplayName {
						t.Fatalf("display name = %q, want %q", fast.DisplayName, wantDisplayName)
					}
					fast.Thinking.Levels[0] = "changed"
					if again := lookup(fast.ID); again.Thinking.Levels[0] == "changed" {
						t.Fatal("static lookup metadata aliases a previous result")
					}
				})
			}
		})
	}
}
