package main

import (
	"bytes"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"sort"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/regexp"
)

// responseFormat is a compiled OpenAI response_format for JSON output.
type responseFormat struct {
	schemaJSON []byte
	schema     map[string]any
	objectOnly bool
}

// compileFormat parses response_format. It returns nil for absent or text formats.
func compileFormat(raw json.RawMessage) (*responseFormat, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var format struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"json_schema"`
	}
	if errUnmarshal := json.Unmarshal(raw, &format); errUnmarshal != nil {
		return nil, newAPIError(http.StatusBadRequest, "invalid_request_error", "response_format must be an object")
	}
	switch format.Type {
	case "", "text":
		return nil, nil
	case "json_object":
		return &responseFormat{schemaJSON: []byte(`{"type":"object"}`), objectOnly: true}, nil
	case "json_schema":
		var schema map[string]any
		if errUnmarshal := json.Unmarshal(format.JSONSchema.Schema, &schema); errUnmarshal != nil || schema == nil {
			return nil, newAPIError(http.StatusBadRequest, "invalid_request_error", "response_format.json_schema.schema must be a JSON object")
		}
		compact, _ := json.Marshal(schema)
		return &responseFormat{schemaJSON: compact, schema: schema}, nil
	default:
		return nil, newAPIError(http.StatusBadRequest, "invalid_request_error", "response_format.type must be text, json_object or json_schema")
	}
}

var fencePattern = regexp.MustCompile("(?is)^```(?:json)?\\s*\\n(.*?)\\n```$")

// check parses a reply and returns its compact JSON or a correction hint.
func (f *responseFormat) check(content string) (string, string) {
	text := strings.TrimSpace(content)
	if match := fencePattern.FindStringSubmatch(text); match != nil {
		text = strings.TrimSpace(match[1])
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || decoder.More() {
		return "", "Return one complete valid JSON data instance, without prose or Markdown"
	}
	if _, isObject := value.(map[string]any); f.objectOnly && !isObject {
		return "", "The root value must be a JSON object"
	}
	if f.schema != nil {
		if problem := validate(f.schema, f.schema, value, ""); problem != "" {
			return "", problem
		}
	}
	compact, _ := json.Marshal(value)
	return string(compact), ""
}

// validate checks a practical subset of JSON Schema. Unknown keywords are ignored.
func validate(root, schema map[string]any, value any, path string) string {
	budget := validationBudget{remaining: 4096}
	problem := budget.validate(root, schema, value, path)
	if budget.exhausted {
		return "JSON Schema validation exceeds complexity limit"
	}
	return problem
}

// Bound both recursion and total work, including non-consuming $ref cycles and
// branching combinators. Productive recursive schemas remain supported.
type validationBudget struct {
	remaining int
	depth     int
	exhausted bool
}

func (b *validationBudget) validate(root, schema map[string]any, value any, path string) string {
	if b.remaining == 0 || b.depth >= 128 {
		b.exhausted = true
		return "JSON Schema validation exceeds complexity limit"
	}
	b.remaining--
	b.depth++
	defer func() { b.depth-- }()
	at := path
	if at == "" {
		at = "/"
	}
	if ref, ok := schema["$ref"].(string); ok {
		target := resolveRef(root, ref)
		if target == nil {
			return fmt.Sprintf("%s unresolvable $ref %q", at, ref)
		}
		return b.validate(root, target, value, path)
	}
	if types, ok := schemaTypes(schema["type"]); ok && !matchesAnyType(types, value) {
		return fmt.Sprintf("%s must be %s", at, strings.Join(types, " or "))
	}
	if enum, ok := schema["enum"].([]any); ok && !containsJSON(enum, value) {
		return fmt.Sprintf("%s must be one of the allowed values", at)
	}
	if constant, ok := schema["const"]; ok && !jsonEqual(constant, value) {
		return fmt.Sprintf("%s must equal the constant value", at)
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		options, ok := schema[key].([]any)
		if !ok {
			continue
		}
		matches := 0
		for _, option := range options {
			if sub, okSub := option.(map[string]any); okSub && b.validate(root, sub, value, path) == "" {
				matches++
			}
		}
		if matches == 0 || (key == "oneOf" && matches > 1) {
			return fmt.Sprintf("%s must match %s", at, key)
		}
	}
	if all, ok := schema["allOf"].([]any); ok {
		for _, option := range all {
			if sub, okSub := option.(map[string]any); okSub {
				if problem := b.validate(root, sub, value, path); problem != "" {
					return problem
				}
			}
		}
	}
	switch typed := value.(type) {
	case map[string]any:
		return b.validateObject(root, schema, typed, path)
	case []any:
		return b.validateArray(root, schema, typed, path)
	case string:
		if limit, ok := number(schema["minLength"]); ok && float64(len([]rune(typed))) < limit {
			return fmt.Sprintf("%s must NOT have fewer than %v characters", at, limit)
		}
		if limit, ok := number(schema["maxLength"]); ok && float64(len([]rune(typed))) > limit {
			return fmt.Sprintf("%s must NOT have more than %v characters", at, limit)
		}
		if pattern, ok := schema["pattern"].(string); ok {
			if re, errCompile := regexp.Compile(pattern); errCompile == nil && !re.MatchString(typed) {
				return fmt.Sprintf("%s must match pattern %q", at, pattern)
			}
		}
	case json.Number:
		n, _ := typed.Float64()
		if limit, ok := number(schema["minimum"]); ok && n < limit {
			return fmt.Sprintf("%s must be >= %v", at, limit)
		}
		if limit, ok := number(schema["maximum"]); ok && n > limit {
			return fmt.Sprintf("%s must be <= %v", at, limit)
		}
	}
	return ""
}

func (b *validationBudget) validateObject(root, schema, object map[string]any, path string) string {
	at := path
	if at == "" {
		at = "/"
	}
	if required, ok := schema["required"].([]any); ok {
		for _, name := range required {
			key, _ := name.(string)
			if _, present := object[key]; !present {
				return fmt.Sprintf("%s must have required property '%s'", at, key)
			}
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		childPath := path + "/" + key
		if sub, ok := properties[key].(map[string]any); ok {
			if problem := b.validate(root, sub, object[key], childPath); problem != "" {
				return problem
			}
			continue
		}
		switch extra := schema["additionalProperties"].(type) {
		case bool:
			if !extra {
				return fmt.Sprintf("%s must NOT have additional property '%s'", at, key)
			}
		case map[string]any:
			if problem := b.validate(root, extra, object[key], childPath); problem != "" {
				return problem
			}
		}
	}
	return ""
}

func (b *validationBudget) validateArray(root, schema map[string]any, array []any, path string) string {
	at := path
	if at == "" {
		at = "/"
	}
	if limit, ok := number(schema["minItems"]); ok && float64(len(array)) < limit {
		return fmt.Sprintf("%s must NOT have fewer than %v items", at, limit)
	}
	if limit, ok := number(schema["maxItems"]); ok && float64(len(array)) > limit {
		return fmt.Sprintf("%s must NOT have more than %v items", at, limit)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		for index, item := range array {
			if problem := b.validate(root, items, item, fmt.Sprintf("%s/%d", path, index)); problem != "" {
				return problem
			}
		}
	}
	return ""
}

func resolveRef(root map[string]any, ref string) map[string]any {
	if ref == "#" {
		return root
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil
	}
	var current any = root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[part]
	}
	target, _ := current.(map[string]any)
	return target
}

func schemaTypes(raw any) ([]string, bool) {
	switch typed := raw.(type) {
	case string:
		return []string{typed}, true
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if name, ok := item.(string); ok {
				out = append(out, name)
			}
		}
		return out, len(out) > 0
	}
	return nil, false
}

func matchesAnyType(types []string, value any) bool {
	for _, name := range types {
		switch name {
		case "object":
			if _, ok := value.(map[string]any); ok {
				return true
			}
		case "array":
			if _, ok := value.([]any); ok {
				return true
			}
		case "string":
			if _, ok := value.(string); ok {
				return true
			}
		case "boolean":
			if _, ok := value.(bool); ok {
				return true
			}
		case "null":
			if value == nil {
				return true
			}
		case "number":
			if _, ok := value.(json.Number); ok {
				return true
			}
		case "integer":
			if n, ok := value.(json.Number); ok {
				f, errFloat := n.Float64()
				if errFloat == nil && f == math.Trunc(f) {
					return true
				}
			}
		}
	}
	return false
}

func number(raw any) (float64, bool) {
	value, ok := raw.(float64)
	return value, ok
}

func containsJSON(options []any, value any) bool {
	for _, option := range options {
		if jsonEqual(option, value) {
			return true
		}
	}
	return false
}

// jsonEqual compares schema literals (float64 numbers) with reply values (json.Number).
func jsonEqual(a, b any) bool {
	return reflect.DeepEqual(normalizeJSON(a), normalizeJSON(b))
}

func normalizeJSON(value any) any {
	raw, _ := json.Marshal(value)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}
