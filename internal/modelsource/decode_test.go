package modelsource

import (
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
)

func mustDecode(t *testing.T, kind, raw string) Page {
	t.Helper()
	p, e := Decode(kind, []byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	return p
}

func TestEmptyAndMalformed(t *testing.T) {
	for _, kind := range []string{"openai", "nvidia", "openrouter", "anthropic"} {
		suffix := ""
		if kind == "anthropic" {
			suffix = `,"has_more":false,"last_id":null`
		}
		p := mustDecode(t, kind, `{"data":[]`+suffix+`}`)
		if p.Models == nil || len(p.Models) != 0 {
			t.Fatal("empty page not retained")
		}
		for _, raw := range []string{`{}`, `null`, `[]`, `{"data":null}`, `{"data":{}}`, `{"data":[null]}`, `{"data":[{}]}`, `{"data":[{"id":null}]}`, `{"data":[{"id":""}]}`, `{"data":[{"id":" m"}]}`, `{"data":[{"id":"m"},{"id":"m"}]}`, `{"data":[],"data":[]}`, `{"data":[]} {}`, `{"data":[{"id":"a","id":"b"}]}`} {
			if _, e := Decode(kind, []byte(raw)); e == nil {
				t.Errorf("%s accepted %s", kind, raw)
			}
		}
	}
	if _, e := Decode("guessed", []byte(`{"data":[]}`)); e == nil {
		t.Fatal("unknown adapter accepted")
	}
}

func TestSparseInventoryDoesNotInfer(t *testing.T) {
	for _, kind := range []string{"openai", "nvidia"} {
		p := mustDecode(t, kind, `{"data":[{"id":"Vendor/Model-vision-reasoning","object":"model","created":1,"owned_by":"someone","context_length":999,"endpoints":["/v1/chat/completions"]},{"id":"vendor/model-vision-reasoning"}]}`)
		if p.Models[0].ID != "Vendor/Model-vision-reasoning" || len(p.Models) != 2 {
			t.Fatal("identity normalized")
		}
		if !p.Models[0].Available.Known || !p.Models[0].Available.Value {
			t.Fatal("inventory missing")
		}
		if !reflect.DeepEqual(p.Models[0].Capabilities, Capabilities{}) {
			t.Fatal("sparse data inferred capabilities")
		}
	}
}

func TestOpenRouterRich(t *testing.T) {
	p := mustDecode(t, "openrouter", `{"data":[{"id":"x/y","name":"Y","endpoints":["/api/v1/embeddings","/api/alpha/decisions","/future/operation"],"architecture":{"input_modalities":["text","image"],"output_modalities":["embeddings","decisions"]},"context_length":10000,"top_provider":{"context_length":9000,"max_completion_tokens":4000},"reasoning":{"mandatory":false,"supported_efforts":["high","future"],"supports_max_tokens":true}}]}`)
	c := p.Models[0].Capabilities
	if !c.ImageInput.Value || c.MaxOutputTokens.Known || c.MaxInputTokens.Known || c.ContextLength.Value != 10000 {
		t.Fatalf("bad capabilities: %+v", c)
	}
	if !reflect.DeepEqual(c.Operations.Value, []string{"/api/v1/embeddings", "/api/alpha/decisions", "/future/operation"}) {
		t.Fatal("operations transformed")
	}
	if !c.Reasoning.CanDisable.Known || !c.Reasoning.CanDisable.Value || !c.Reasoning.BudgetSupported.Value || !reflect.DeepEqual(c.Reasoning.Efforts.Value, []string{"high", "future"}) {
		t.Fatal("reasoning evidence lost")
	}
	for _, fragment := range []string{`"context_length":-1`, `"context_length":9007199254740992`, `"context_length":1.5`, `"context_length":"2"`, `"endpoints":[null]`, `"endpoints":["a","a"]`, `"architecture":[]`, `"top_provider":{"max_completion_tokens":-1}`, `"reasoning":{"mandatory":"false"}`, `"reasoning":{"supported_efforts":[null]}`} {
		if _, e := Decode("openrouter", []byte(`{"data":[{"id":"a",`+fragment+`}]}`)); e == nil {
			t.Errorf("accepted %s", fragment)
		}
	}
}

func TestOpenRouterReasoningUnknownFalseNull(t *testing.T) {
	cases := []struct {
		raw                                 string
		effortsKnown, disableKnown, disable bool
		efforts                             int
	}{
		{``, false, false, false, 0},
		{`,"reasoning":null`, false, false, false, 0},
		{`,"reasoning":{}`, false, false, false, 0},
		{`,"reasoning":{"mandatory":false}`, false, true, true, 0},
		{`,"reasoning":{"mandatory":true,"supported_efforts":null}`, true, true, false, 6},
		{`,"reasoning":{"mandatory":false,"supported_efforts":null}`, true, true, true, 7},
		{`,"reasoning":{"mandatory":false,"supported_efforts":[]}`, true, true, true, 0},
	}
	for _, tt := range cases {
		r := mustDecode(t, "openrouter", `{"data":[{"id":"m"`+tt.raw+`}]}`).Models[0].Capabilities.Reasoning
		if r.Efforts.Known != tt.effortsKnown || r.CanDisable.Known != tt.disableKnown || r.CanDisable.Value != tt.disable || len(r.Efforts.Value) != tt.efforts {
			t.Errorf("%s: %+v", tt.raw, r)
		}
	}
}

func TestAnthropicRichAndLifecycle(t *testing.T) {
	raw := `{"data":[{"id":"exact","lifecycle":"deprecated","retires_at":"2000-01-01T00:00:00Z","max_input_tokens":200000,"max_tokens":8192,"capabilities":{"image_input":{"supported":false},"thinking":{"supported":false,"types":{"enabled":{"supported":false},"disabled":{"supported":true},"adaptive":{"supported":false}}},"effort":{"supported":true,"low":{"supported":true},"medium":{"supported":false},"high":{"supported":true},"xhigh":{"supported":false},"max":{"supported":false}}}},{"id":"retired","lifecycle":"retired","capabilities":null},{"id":"unknown"}],"has_more":true,"last_id":"unknown"}`
	p := mustDecode(t, "anthropic", raw)
	c := p.Models[0].Capabilities
	if !p.HasMore || p.NextCursor != "unknown" || !p.Models[0].Available.Value || p.Models[1].Available.Value || !p.Models[1].Available.Known {
		t.Fatal("lifecycle/pagination")
	}
	if c.ContextLength.Known || c.MaxInputTokens.Value != 200000 || c.MaxOutputTokens.Value != 8192 {
		t.Fatal("input bound conflated")
	}
	if !c.ImageInput.Known || c.ImageInput.Value || !c.Reasoning.Supported.Known || c.Reasoning.Supported.Value || !c.Reasoning.CanDisable.Value || !c.Reasoning.EffortSupported.Value {
		t.Fatal("false lost or effort coupled to thinking")
	}
	if !reflect.DeepEqual(c.Reasoning.Efforts.Value, []string{"low", "high"}) {
		t.Fatal("efforts not exact")
	}
	if p.Models[2].Capabilities.ImageInput.Known {
		t.Fatal("absent became false")
	}
	for _, bad := range []string{`{"data":[]}`, `{"data":[],"has_more":null}`, `{"data":[],"has_more":true,"last_id":"m"}`, `{"data":[{"id":"m"}],"has_more":true,"last_id":"other"}`, `{"data":[{"id":"m","lifecycle":"future"}],"has_more":false}`, `{"data":[{"id":"m","max_input_tokens":-1}],"has_more":false}`, `{"data":[{"id":"m","capabilities":{"image_input":{"supported":"false"}}}],"has_more":false}`} {
		if _, e := Decode("anthropic", []byte(bad)); e == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestEndpointConstraints(t *testing.T) {
	raw := `{"data":{"id":"x/y","endpoints":[{"provider_name":"A","status":0,"context_length":1000,"max_prompt_tokens":900,"max_completion_tokens":300,"supported_parameters":["tools","temperature"]},{"provider_name":"B","status":-1,"context_length":500,"max_prompt_tokens":400,"max_completion_tokens":100,"supported_parameters":["temperature"]}]}}`
	p, e := DecodeOpenRouterEndpoints([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	c := ConservativeEndpointConstraints(p.Endpoints)
	if c.ContextLength.Value != 500 || c.MaxInputTokens.Value != 400 || c.MaxOutputTokens.Value != 100 || !reflect.DeepEqual(c.SupportedParameters.Value, []string{"temperature"}) {
		t.Fatalf("not minimum/intersection: %+v", c)
	}
	c = ConservativeEndpointConstraints(p.Endpoints[:1])
	if c.MaxOutputTokens.Value != 300 {
		t.Fatal("explicit eligibility ignored")
	}
	p.Endpoints[1].Constraints.MaxOutputTokens = Field[int64]{}
	if ConservativeEndpointConstraints(p.Endpoints).MaxOutputTokens.Known {
		t.Fatal("unknown route not conservative")
	}
	if ConservativeEndpointConstraints(nil).ContextLength.Known {
		t.Fatal("empty routes claim bounds")
	}
	for _, bad := range []string{`{}`, `{"data":null}`, `{"data":{"id":"m"}}`, `{"data":{"id":"m","endpoints":null}}`, strings.Replace(raw, `"context_length":1000`, `"context_length":-1`, 1), strings.Replace(raw, `"status":0`, `"status":false`, 1)} {
		if _, e := DecodeOpenRouterEndpoints([]byte(bad)); e == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	p, e = DecodeOpenRouterEndpoints([]byte(`{"data":{"id":"m","endpoints":[]}}`))
	if e != nil || p.Endpoints == nil {
		t.Fatal("valid empty endpoints rejected")
	}
}

func TestSafeProjectionRoundTrip(t *testing.T) {
	p := mustDecode(t, "openrouter", `{"data":[{"id":"m","api_key":"secret","url":"private","name":"M","context_length":null,"architecture":null,"reasoning":null}]}`)
	raw, e := json.Marshal(p)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "private") {
		t.Fatal("unallowlisted evidence leaked")
	}
}
