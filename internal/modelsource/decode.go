package modelsource

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"github.com/MoeForge/moego/json"
)

type object map[string]json.RawMessage

// Decode validates a complete provider page. Unknown additive properties are
// ignored; malformed known properties invalidate the entire page atomically.
func Decode(kind string, raw []byte) (Page, error) {
	if kind != "openrouter" && kind != "anthropic" && kind != "openai" && kind != "nvidia" && kind != "deepseek" && kind != "local-strata" {
		return Page{}, fmt.Errorf("unsupported model source %q", kind)
	}
	if err := validateJSON(raw); err != nil {
		return Page{}, err
	}
	root, err := asObject(raw)
	if err != nil {
		return Page{}, err
	}
	data, ok := root["data"]
	if !ok || isNull(data) {
		return Page{}, fmt.Errorf("data must be an array")
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(data, &rows); err != nil {
		return Page{}, fmt.Errorf("data: %w", err)
	}
	page := Page{Models: make([]Model, 0, len(rows))}
	seen := map[string]bool{}
	for i, row := range rows {
		obj, err := asObject(row)
		if err != nil {
			return Page{}, fmt.Errorf("data[%d]: %w", i, err)
		}
		model, err := decodeModel(kind, obj)
		if err != nil {
			return Page{}, fmt.Errorf("data[%d]: %w", i, err)
		}
		if seen[model.ID] {
			return Page{}, fmt.Errorf("duplicate model id %q", model.ID)
		}
		seen[model.ID] = true
		page.Models = append(page.Models, model)
	}
	if kind == "anthropic" {
		more, err := scalar[bool](kind, root, "has_more", "account")
		if err != nil {
			return Page{}, err
		}
		if !more.Known {
			return Page{}, fmt.Errorf("has_more is required")
		}
		page.HasMore = more.Value
		cursor, err := scalar[string](kind, root, "last_id", "account")
		if err != nil {
			return Page{}, err
		}
		page.NextCursor = cursor.Value
		if page.HasMore && (len(rows) == 0 || !cursor.Known || cursor.Value == "" || cursor.Value != page.Models[len(rows)-1].ID) {
			return Page{}, fmt.Errorf("has_more requires a matching last_id and nonempty page")
		}
	}
	return page, nil
}

func decodeModel(kind string, obj object) (Model, error) {
	id, err := scalar[string](kind, obj, "id", "account")
	if err != nil {
		return Model{}, err
	}
	if !id.Known || id.Value == "" || strings.TrimSpace(id.Value) != id.Value {
		return Model{}, fmt.Errorf("nonempty exact id required")
	}
	m := Model{ID: id.Value, Available: evidence(kind, "id", "inventory", true)}
	switch kind {
	case "openrouter":
		m.Name, err = scalar[string](kind, obj, "name", "canonical")
		if err != nil {
			return Model{}, err
		}
		err = decodeRouterCapabilities(kind, obj, &m.Capabilities)
	case "deepseek":
		err = decodeDeepSeek(obj, &m.Capabilities)
	case "local-strata":
		err = decodeLocalStrata(obj, &m.Capabilities)
	case "anthropic":
		m.Name, err = scalar[string](kind, obj, "display_name", "account")
		if err != nil {
			return Model{}, err
		}
		m.Lifecycle, err = scalar[string](kind, obj, "lifecycle", "account")
		if err != nil {
			return Model{}, err
		}
		if m.Lifecycle.Known {
			switch m.Lifecycle.Value {
			case "active", "deprecated":
			case "retired":
				m.Available = evidence(kind, "lifecycle", "account", false)
			default:
				return Model{}, fmt.Errorf("unknown lifecycle %q", m.Lifecycle.Value)
			}
		}
		err = decodeAnthropic(obj, &m.Capabilities)
	}
	return m, err
}

func scalar[T any](kind string, obj object, key, scope string) (Field[T], error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		return Field[T]{}, nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return Field[T]{}, fmt.Errorf("%s: %w", key, err)
	}
	return evidence(kind, key, scope, v), nil
}

func number(kind string, obj object, key, scope string) (Field[int64], error) {
	f, err := scalar[int64](kind, obj, key, scope)
	if err == nil && f.Known && (f.Value < 0 || f.Value > 9007199254740991) {
		err = fmt.Errorf("%s: token bound out of safe range", key)
	}
	return f, err
}

func list(kind string, obj object, key, scope string) (Field[[]string], error) {
	raw, ok := obj[key]
	if !ok || isNull(raw) {
		return Field[[]string]{}, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return Field[[]string]{}, fmt.Errorf("%s: expected string array", key)
	}
	values := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, r := range entries {
		var v string
		if isNull(r) || json.Unmarshal(r, &v) != nil || v == "" {
			return Field[[]string]{}, fmt.Errorf("%s: invalid string entry", key)
		}
		if seen[v] {
			return Field[[]string]{}, fmt.Errorf("%s: duplicate %q", key, v)
		}
		seen[v] = true
		values = append(values, v)
	}
	return evidence(kind, key, scope, values), nil
}

func nested(obj object, key string) (object, error) {
	r, ok := obj[key]
	if !ok || isNull(r) {
		return nil, nil
	}
	o, e := asObject(r)
	if e != nil {
		return nil, fmt.Errorf("%s: %w", key, e)
	}
	return o, nil
}
func asObject(raw []byte) (object, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return nil, fmt.Errorf("expected object")
	}
	var obj object
	err := json.Unmarshal(raw, &obj)
	return obj, err
}
func isNull(raw []byte) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }
func rawArray(raw []byte) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	err := json.Unmarshal(raw, &rows)
	return rows, err
}

// encoding/json otherwise silently accepts duplicate object properties.
func validateJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 128 {
			return fmt.Errorf("JSON nesting exceeds limit")
		}
		t, err := d.Token()
		if err != nil {
			return err
		}
		delim, ok := t.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return err
				}
				s, ok := key.(string)
				if !ok {
					return fmt.Errorf("invalid object key")
				}
				if seen[s] {
					return fmt.Errorf("duplicate JSON field %q", s)
				}
				seen[s] = true
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for d.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unexpected delimiter")
		}
		_, err = d.Token()
		return err
	}
	if err := walk(0); err != nil {
		return fmt.Errorf("invalid catalog JSON: %w", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}
