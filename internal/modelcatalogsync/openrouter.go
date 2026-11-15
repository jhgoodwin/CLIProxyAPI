package modelcatalogsync

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
)

const maxOpenRouterModels = 1000

// enrichOpenRouter fetches route evidence serially, without inferring a model slug
// or selecting providers. The account-scoped inventory may be narrower than the
// endpoint listing; reducing that conservative superset cannot overstate limits.
// client is the refresh's private client, which rejects credentialed redirects.
func enrichOpenRouter(ctx context.Context, route Route, client *http.Client, snapshot *Snapshot) error {
	if snapshot == nil || client == nil {
		return fmt.Errorf("missing OpenRouter refresh state")
	}
	if len(snapshot.Models) > maxOpenRouterModels {
		return fmt.Errorf("OpenRouter model limit exceeded")
	}
	// Validate the configured origin using the same rules as inventory requests.
	if _, err := inventoryURL(route, ""); err != nil {
		return err
	}
	base, err := url.Parse(route.BaseURL)
	if err != nil {
		return fmt.Errorf("invalid source base URL")
	}
	models := append([]modelsource.Model(nil), snapshot.Models...)
	remaining := maxBytes
	for i := range models {
		model := &models[i]
		if !openRouterChat(model.Capabilities.Operations) {
			continue
		}
		if model.ID == "" {
			return fmt.Errorf("missing exact OpenRouter model ID")
		}
		endpoint := *base
		endpoint.Path = strings.TrimRight(base.Path, "/") + "/models/" + model.ID + "/endpoints"
		segments := strings.Split(model.ID, "/")
		for j, segment := range segments {
			segments[j] = url.PathEscape(segment)
			// Preserve literal dot segments rather than allowing path normalization.
			if segment == "." || segment == ".." {
				segments[j] = strings.ReplaceAll(segment, ".", "%2E")
			}
		}
		endpoint.RawPath = strings.TrimRight(base.EscapedPath(), "/") + "/models/" + strings.Join(segments, "/") + "/endpoints"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return fmt.Errorf("invalid OpenRouter endpoint request")
		}
		req.Header = route.Headers.Clone()
		if req.Header == nil {
			req.Header = make(http.Header)
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("OpenRouter endpoint request failed")
		}
		data, errRead := io.ReadAll(io.LimitReader(resp.Body, int64(remaining)+1))
		errClose := resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("OpenRouter endpoint HTTP status %d", resp.StatusCode)
		}
		remaining -= len(data)
		if errRead != nil || errClose != nil || remaining < 0 {
			return fmt.Errorf("OpenRouter endpoint responses unreadable or too large")
		}
		page, err := modelsource.DecodeOpenRouterEndpoints(data)
		if err != nil {
			return fmt.Errorf("invalid OpenRouter endpoint evidence: %w", err)
		}
		if page.ID != model.ID {
			// Some official aliases resolve to another endpoint identity without
			// publishing an exact identity relationship. Do not fuzzy-match or use
			// that metadata; inventory remains valid but route bounds are unknown.
			model.Capabilities.ContextLength = modelsource.Field[int64]{}
			model.Capabilities.MaxInputTokens = modelsource.Field[int64]{}
			model.Capabilities.MaxOutputTokens = modelsource.Field[int64]{}
			model.Capabilities.SupportedParameters = modelsource.Field[[]string]{}
			continue
		}
		// No status, provider-name, or tag filter is justified by verified account
		// eligibility. Unknown evidence on any returned route stays unknown, and
		// modelwide context must never survive as a claimed universal route bound.
		constraints := modelsource.ConservativeEndpointConstraints(page.Endpoints)
		model.Capabilities.ContextLength = constraints.ContextLength
		model.Capabilities.MaxInputTokens = constraints.MaxInputTokens
		model.Capabilities.MaxOutputTokens = constraints.MaxOutputTokens
		model.Capabilities.SupportedParameters = constraints.SupportedParameters
	}
	if snapshot.Models != nil {
		snapshot.Models = models
	}
	return nil
}

func openRouterChat(operations modelsource.Field[[]string]) bool {
	if !operations.Known {
		return false
	}
	for _, operation := range operations.Value {
		if operation == "/api/v1/chat/completions" || operation == "/api/v1/messages" || operation == "/api/v1/responses" {
			return true
		}
	}
	return false
}
