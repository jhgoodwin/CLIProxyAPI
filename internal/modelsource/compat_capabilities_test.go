package modelsource

import (
	"fmt"
	"os"
	"reflect"
	"testing"
)

func TestExplicitCompatCapturedCapabilities(t *testing.T) {
	for _, kind := range []string{"deepseek", "local-strata"} {
		t.Run(kind, func(t *testing.T) {
			raw, err := os.ReadFile("testdata/" + kind + ".json")
			if err != nil {
				t.Fatal(err)
			}
			page, err := Decode(kind, raw)
			if err != nil {
				t.Fatal(err)
			}
			wantCount := 2
			if kind == "local-strata" {
				wantCount = 1
			}
			if len(page.Models) != wantCount {
				t.Fatal(page)
			}
			for i, m := range page.Models {
				c := m.Capabilities
				context := int64(1048576)
				inputs := []string{"text", "image"}
				if kind == "local-strata" {
					context = 262144
				} else if i == 1 {
					inputs = []string{"text"}
				}
				if !c.ContextLength.Known || c.ContextLength.Value != context || !reflect.DeepEqual(c.InputModalities.Value, inputs) || !reflect.DeepEqual(c.OutputModalities.Value, []string{"text"}) {
					t.Fatalf("wrong facts: %+v", c)
				}
				if c.SupportedParameters.Known || c.Reasoning.Supported.Known || c.Reasoning.CanDisable.Known || c.Operations.Known {
					t.Fatalf("invented facts: %+v", c)
				}
				if kind == "deepseek" {
					if c.MaxOutputTokens.Value != 393216 || !reflect.DeepEqual(c.Reasoning.Efforts.Value, []string{"low", "high", "max"}) {
						t.Fatal(c)
					}
				} else if c.MaxOutputTokens.Known || c.Reasoning.Efforts.Known {
					t.Fatal(c)
				}
			}
			for _, sparse := range []string{"openai", "nvidia"} {
				p, err := Decode(sparse, raw)
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range p.Models {
					if !reflect.DeepEqual(m.Capabilities, Capabilities{}) {
						t.Fatalf("%s promoted rich facts", sparse)
					}
				}
			}
		})
	}
}

func TestExplicitCompatUnknownEmptyAndAtomicMalformed(t *testing.T) {
	for _, kind := range []string{"deepseek", "local-strata"} {
		for _, fields := range []string{"", `,"context_window":null,"max_output_tokens":null,"input_modalities":null,"output_modalities":null,"supported_parameters":null,"effort":null,"architecture":null,"meta":null`} {
			p, err := Decode(kind, []byte(`{"data":[{"id":"unknown"`+fields+`}]}`))
			if err != nil || !reflect.DeepEqual(p.Models[0].Capabilities, Capabilities{}) {
				t.Fatalf("%s unknown: %+v %v", kind, p, err)
			}
		}
	}
	p, err := Decode("deepseek", []byte(`{"data":[{"id":"empty","input_modalities":[],"output_modalities":[],"supported_parameters":[],"effort":{"supported_levels":[],"default_level":"not-an-allowed-level"},"api_capabilities":false}]}`))
	if err != nil {
		t.Fatal(err)
	}
	c := p.Models[0].Capabilities
	if !c.InputModalities.Known || c.InputModalities.Value == nil || !c.OutputModalities.Known || !c.SupportedParameters.Known || !c.Reasoning.Efforts.Known || c.Reasoning.Efforts.Value == nil || c.Reasoning.Supported.Known {
		t.Fatal(c)
	}
	for _, tc := range []struct{ kind, fields string }{
		{"deepseek", `"context_window":-1`}, {"deepseek", `"context_window":1.5`}, {"deepseek", `"context_window":9007199254740992`}, {"deepseek", `"max_output_tokens":"4"`},
		{"deepseek", `"input_modalities":{}`}, {"deepseek", `"output_modalities":[null]`}, {"deepseek", `"supported_parameters":["x","x"]`}, {"deepseek", `"effort":false`}, {"deepseek", `"effort":{"supported_levels":[1]}`},
		{"local-strata", `"architecture":[]`}, {"local-strata", `"architecture":{"input_modalities":[""]}`}, {"local-strata", `"architecture":{"output_modalities":false}`}, {"local-strata", `"meta":false`}, {"local-strata", `"meta":{"n_ctx":-1}`},
	} {
		t.Run(fmt.Sprintf("%s/%s", tc.kind, tc.fields), func(t *testing.T) {
			p, err := Decode(tc.kind, []byte(`{"data":[{"id":"valid"},{"id":"bad",`+tc.fields+`}]}`))
			if err == nil || len(p.Models) != 0 {
				t.Fatalf("non-atomic malformed result: %+v %v", p, err)
			}
		})
	}
	p, err = Decode("local-strata", []byte(`{"data":[{"id":"empty","architecture":{"input_modalities":[],"output_modalities":[]},"meta":{"n_ctx":null}}]}`))
	if err != nil || !p.Models[0].Capabilities.InputModalities.Known || p.Models[0].Capabilities.InputModalities.Value == nil || p.Models[0].Capabilities.ContextLength.Known {
		t.Fatalf("strata empty: %+v %v", p, err)
	}
}
