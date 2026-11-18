package modelcatalogsync

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
)

func routerSnapshot(ids ...string) *Snapshot {
	s := &Snapshot{Models: []modelsource.Model{}}
	for _, id := range ids {
		s.Models = append(s.Models, modelsource.Model{ID: id, Capabilities: modelsource.Capabilities{
			Operations:          modelsource.Field[[]string]{Known: true, Value: []string{"/api/v1/chat/completions"}},
			ContextLength:       modelsource.Field[int64]{Known: true, Value: 999999},
			MaxInputTokens:      modelsource.Field[int64]{Known: true, Value: 999999},
			MaxOutputTokens:     modelsource.Field[int64]{Known: true, Value: 999999},
			SupportedParameters: modelsource.Field[[]string]{Known: true, Value: []string{"modelwide-only"}},
		}})
	}
	return s
}

func endpointBody(id, endpoints string) string {
	encoded, _ := json.Marshal(id)
	return `{"data":{"id":` + string(encoded) + `,"endpoints":` + endpoints + `}}`
}

func TestEnrichOpenRouterConservativeAllRoutes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models/vendor/exact:free/endpoints" || r.URL.RawQuery != "" {
			t.Errorf("unexpected exact endpoint %s", r.URL.String())
		}
		if r.Header.Get("Authorization") != "Bearer private" || r.Header.Get("Accept") != "application/json" {
			t.Error("missing configured headers")
		}
		_, _ = io.WriteString(w, endpointBody("vendor/exact:free", `[
			{"provider_name":"first","status":0,"context_length":10000,"max_prompt_tokens":9000,"max_completion_tokens":2000,"supported_parameters":["temperature","tools"]},
			{"provider_name":"different","status":-1,"context_length":8000,"max_prompt_tokens":7000,"max_completion_tokens":1000,"supported_parameters":["tools","seed"]}
		]`))
	}))
	defer server.Close()
	snapshot := routerSnapshot("vendor/exact:free")
	route := Route{Kind: "openrouter", BaseURL: server.URL + "/api/v1", Headers: http.Header{"Authorization": {"Bearer private"}}}
	if err := enrichOpenRouter(context.Background(), route, server.Client(), snapshot); err != nil {
		t.Fatal(err)
	}
	c := snapshot.Models[0].Capabilities
	if !c.ContextLength.Known || c.ContextLength.Value != 8000 || !c.MaxInputTokens.Known || c.MaxInputTokens.Value != 7000 || !c.MaxOutputTokens.Known || c.MaxOutputTokens.Value != 1000 {
		t.Fatalf("incorrect intersection: %+v", c)
	}
	if !c.SupportedParameters.Known || !reflect.DeepEqual(c.SupportedParameters.Value, []string{"tools"}) {
		t.Fatalf("parameters: %+v", c.SupportedParameters)
	}
}

func TestEnrichOpenRouterUnknownAndEmptyOverwriteModelwide(t *testing.T) {
	for _, endpoints := range []string{
		`[]`,
		`[{}]`,
		`[{"context_length":100,"max_prompt_tokens":80,"max_completion_tokens":20,"supported_parameters":["tools"]},{}]`,
		`[{"context_length":100,"max_prompt_tokens":80,"max_completion_tokens":20,"supported_parameters":["tools"]},{"context_length":null,"max_prompt_tokens":null,"max_completion_tokens":null,"supported_parameters":null}]`,
	} {
		t.Run(endpoints, func(t *testing.T) {
			client := routerClient(func(r *http.Request) (*http.Response, error) {
				return routerResponse(200, endpointBody("a", endpoints)), nil
			})
			snapshot := routerSnapshot("a")
			if err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test/api/v1"}, client, snapshot); err != nil {
				t.Fatal(err)
			}
			c := snapshot.Models[0].Capabilities
			if c.ContextLength.Known || c.MaxInputTokens.Known || c.MaxOutputTokens.Known || c.SupportedParameters.Known {
				t.Fatalf("unknown route evidence retained modelwide bounds: %+v", c)
			}
		})
	}
}

func TestEnrichOpenRouterUnknownIsPerField(t *testing.T) {
	client := routerClient(func(r *http.Request) (*http.Response, error) {
		return routerResponse(200, endpointBody("a", `[
			{"context_length":100,"max_prompt_tokens":80,"max_completion_tokens":20,"supported_parameters":["tools"]},
			{"context_length":90,"max_prompt_tokens":null,"max_completion_tokens":10,"supported_parameters":[]}
		]`)), nil
	})
	snapshot := routerSnapshot("a")
	if err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test"}, client, snapshot); err != nil {
		t.Fatal(err)
	}
	c := snapshot.Models[0].Capabilities
	if !c.ContextLength.Known || c.ContextLength.Value != 90 || c.MaxInputTokens.Known || !c.MaxOutputTokens.Known || c.MaxOutputTokens.Value != 10 {
		t.Fatalf("independent field reduction failed: %+v", c)
	}
	if !c.SupportedParameters.Known || len(c.SupportedParameters.Value) != 0 {
		t.Fatalf("explicit empty parameter intersection lost: %+v", c.SupportedParameters)
	}
}

func TestEnrichOpenRouterExactEscapedIDAndOperationEligibility(t *testing.T) {
	id := "vendor/../exact ?#%/a%2Fb"
	snapshot := routerSnapshot(id, "messages", "responses", "unknown", "legacy", "image")
	snapshot.Models[1].Capabilities.Operations.Value = []string{"/api/v1/messages"}
	snapshot.Models[2].Capabilities.Operations.Value = []string{"/api/v1/responses"}
	snapshot.Models[3].Capabilities.Operations.Known = false
	snapshot.Models[4].Capabilities.Operations.Value = []string{"/v1/chat/completions"}
	snapshot.Models[5].Capabilities.Operations.Value = []string{"/api/v1/images/generations"}
	var requested []string
	client := routerClient(func(r *http.Request) (*http.Response, error) {
		requested = append(requested, r.URL.EscapedPath())
		modelID := snapshot.Models[len(requested)-1].ID
		if r.URL.RawQuery != "" || r.URL.Fragment != "" {
			t.Error("ID escaped into query or fragment")
		}
		return routerResponse(200, endpointBody(modelID, `[]`)), nil
	})
	if err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test/api/v1"}, client, snapshot); err != nil {
		t.Fatal(err)
	}
	want := []string{"/api/v1/models/vendor/%2E%2E/exact%20%3F%23%25/a%252Fb/endpoints", "/api/v1/models/messages/endpoints", "/api/v1/models/responses/endpoints"}
	if !reflect.DeepEqual(requested, want) {
		t.Fatalf("paths = %v; want %v", requested, want)
	}
}

func TestEnrichOpenRouterResolvedAliasIdentityStaysUnknown(t *testing.T) {
	client := routerClient(func(r *http.Request) (*http.Response, error) {
		return routerResponse(200, endpointBody("unverified-target", `[{"context_length":99999,"max_completion_tokens":9999}]`)), nil
	})
	snapshot := routerSnapshot("alias")
	if err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test"}, client, snapshot); err != nil {
		t.Fatal(err)
	}
	c := snapshot.Models[0].Capabilities
	if c.ContextLength.Known || c.MaxOutputTokens.Known || snapshot.Models[0].ID != "alias" {
		t.Fatal("unverified alias target metadata applied")
	}
}

func TestEnrichOpenRouterFailureDoesNotPartiallyMutate(t *testing.T) {
	for _, failure := range []string{"404", "500", "malformed", "null", "network"} {
		t.Run(failure, func(t *testing.T) {
			calls := 0
			client := routerClient(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return routerResponse(200, endpointBody("a", `[]`)), nil
				}
				switch failure {
				case "404":
					return routerResponse(404, ""), nil
				case "500":
					return routerResponse(500, ""), nil
				case "malformed":
					return routerResponse(200, `{`), nil
				case "wrong-id":
					return routerResponse(200, endpointBody("not-b", `[]`)), nil
				case "null":
					return routerResponse(200, endpointBody("b", `null`)), nil
				default:
					return nil, fmt.Errorf("private network detail")
				}
			})
			snapshot := routerSnapshot("a", "b")
			before, _ := json.Marshal(snapshot)
			err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test"}, client, snapshot)
			if err == nil || strings.Contains(err.Error(), "private network detail") {
				t.Fatalf("error: %v", err)
			}
			after, _ := json.Marshal(snapshot)
			if string(before) != string(after) {
				t.Fatal("partial refresh mutated snapshot")
			}
		})
	}
}

func TestEnrichOpenRouterLimitsAndCancellation(t *testing.T) {
	t.Run("model cap", func(t *testing.T) {
		snapshot := &Snapshot{Models: make([]modelsource.Model, maxOpenRouterModels+1)}
		client := routerClient(func(*http.Request) (*http.Response, error) {
			t.Fatal("request beyond model cap")
			return nil, nil
		})
		if err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test"}, client, snapshot); err == nil {
			t.Fatal("model cap ignored")
		}
	})
	t.Run("aggregate response cap", func(t *testing.T) {
		calls := 0
		client := routerClient(func(r *http.Request) (*http.Response, error) {
			calls++
			id := "a"
			if calls == 2 {
				id = "b"
			}
			return routerResponse(200, endpointBody(id, `[]`)+strings.Repeat(" ", maxBytes/2)), nil
		})
		if err := enrichOpenRouter(context.Background(), Route{Kind: "openrouter", BaseURL: "https://example.test"}, client, routerSnapshot("a", "b")); err == nil || calls != 2 {
			t.Fatalf("aggregate cap: calls=%d error=%v", calls, err)
		}
	})
	t.Run("context propagation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := routerClient(func(r *http.Request) (*http.Response, error) {
			return nil, r.Context().Err()
		})
		if err := enrichOpenRouter(ctx, Route{Kind: "openrouter", BaseURL: "https://example.test"}, client, routerSnapshot("a")); err == nil {
			t.Fatal("canceled fetch succeeded")
		}
	})
}

func TestFetchOpenRouterEndpointRedirectDoesNotForwardAuth(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/models/user" {
			_, _ = io.WriteString(w, `{"data":[{"id":"vendor/exact","endpoints":["/api/v1/chat/completions"]}]}`)
			return
		}
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer server.Close()
	got, _, err := fetch(context.Background(), Route{Kind: "openrouter", BaseURL: server.URL + "/api/v1", Headers: http.Header{"Authorization": {"Bearer private"}}}, nil, time.Now())
	if err == nil || got != nil || hits.Load() != 0 {
		t.Fatalf("redirect followed or partial published: snapshot=%+v err=%v hits=%d", got, err, hits.Load())
	}
}

type routerTransport func(*http.Request) (*http.Response, error)

func (f routerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func routerClient(f routerTransport) *http.Client                           { return &http.Client{Transport: f} }
func routerResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}
