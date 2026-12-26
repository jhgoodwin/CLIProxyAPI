package helps

import (
	"bytes"
	"context"
	"fmt"
	"github.com/MoeForge/moego/json"
	"os"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
)

// discoverHostedImageSlots discovers Responses input images and native Claude file image sources,
// including nested tool result content. Paths are reused for discovery and rewriting.
func discoverHostedImageSlots(body []byte) []string {
	var out []string
	var walk func(ojson.Result, string)
	walk = func(value ojson.Result, path string) {
		if value.IsArray() {
			for i, child := range value.Array() {
				childPath := fmt.Sprintf("%s.%d", path, i)
				if path == "" {
					childPath = fmt.Sprintf("%d", i)
				}
				walk(child, childPath)
			}
			return
		}
		if !value.IsObject() {
			return
		}
		switch value.Get("type").String() {
		case "input_image":
			out = append(out, path)
		case "file":
			if value.Get("file_id").Exists() {
				out = append(out, path)
			}
		case "image":
			if value.Get("source.type").String() == "file" {
				out = append(out, path+".source")
			}
		}
		value.ForEach(func(key, child ojson.Result) bool {
			// JSON object keys are escaped for sjson/gjson paths.
			escaped := strings.NewReplacer("\\", "\\\\", ".", "\\.", "*", "\\*", "?", "\\?").Replace(key.String())
			childPath := escaped
			if path != "" {
				childPath = path + "." + escaped
			}
			walk(child, childPath)
			return true
		})
	}
	walk(ojson.ParseBytes(body), "")
	return out
}

func (r *CodexFileRegistry) resolveHostedFileReferences(ctx context.Context, body []byte, principal string, ttl time.Duration) (context.Context, []byte, error) {
	ids, err := ImageFileIDs(body)
	if err != nil {
		return ctx, nil, err
	}
	if len(ids) == 0 {
		return ctx, body, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(ttl)
	fReq := &FileRequest{Allowed: map[string]bool{}, Pending: map[string]PendingFile{}}
	replacements := map[string]string{}
	for _, id := range ids {
		if !strings.HasPrefix(id, PrototypeFilePrefix) {
			continue
		}
		f, ok := r.files[id]
		if principal == "" || !ok || f.Scope != FileCallerScope(principal) {
			return ctx, nil, fmt.Errorf("unknown or unauthorized file reference")
		}
		if !f.Ready {
			return ctx, nil, fmt.Errorf("file is not ready")
		}
		if f.VariantPath != "" {
			localID := id
			fReq.Pending[id] = PendingFile{Name: "screenshot.png", Read: func(readCtx context.Context) ([]byte, error) {
				if err := readCtx.Err(); err != nil {
					return nil, err
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				r.prune(ttl)
				current, exists := r.files[localID]
				if !exists || current.Scope != FileCallerScope(principal) || !current.Ready {
					return nil, fmt.Errorf("unknown or unauthorized file reference")
				}
				data, err := os.ReadFile(current.VariantPath)
				if err != nil {
					return nil, fmt.Errorf("file content unavailable")
				}
				if len(data) == 0 || len(data) > 20*1024*1024 {
					return nil, fmt.Errorf("file content invalid")
				}
				if err := readCtx.Err(); err != nil {
					return nil, err
				}
				return data, nil
			}}
			fReq.Local = true
		} else {
			if fReq.Owner != "" && fReq.Owner != f.Owner {
				return ctx, nil, fmt.Errorf("all file references must have one owner")
			}
			fReq.Owner = f.Owner
			fReq.Allowed[f.UpstreamID] = true
			replacements[id] = f.UpstreamID
		}
	}
	if len(replacements) == 0 && !fReq.Local {
		return ctx, body, nil
	}
	doc := ojson.NewDoc(body)
	for _, p := range ImageSlots(body) {
		id := ojson.GetBytes(body, p+".file_id").String()
		if value, ok := replacements[id]; ok {
			err = doc.Set(p+".file_id", value)
			if err != nil {
				return ctx, nil, err
			}
		}
	}
	return WithFileRequest(ctx, fReq), doc.Bytes(), nil
}

func ContainsLocalFileID(body []byte) bool {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch t := v.(type) {
		case map[string]any:
			for k, child := range t {
				if k == "file_id" {
					if s, ok := child.(string); ok && (strings.HasPrefix(s, PrototypeFilePrefix) || IsProxyLocalFileID(s)) {
						return true
					}
				}
				if walk(child) {
					return true
				}
			}
		case []any:
			for _, child := range t {
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(value)
}

func validateHostedFilePayload(ctx context.Context, body []byte) error {
	if ContainsLocalFileID(body) {
		return fmt.Errorf("final payload contains unresolved proxy file reference")
	}
	ids, err := ImageFileIDs(body)
	if err != nil {
		return err
	}
	f := FileRequestFromContext(ctx)
	if f != nil && f.Local {
		if err := validateHostedFilePrivacy(body, f.Allowed, f.NativeProvider); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if strings.HasPrefix(id, PrototypeFilePrefix) || (f != nil && !f.Allowed[id]) {
			return fmt.Errorf("final payload contains unresolved or changed file reference")
		}
	}
	return nil
}

// ValidateFilePayloadDoc validates a finalized document without serializing it
// for ordinary requests. File requests and file-rule mutations retain the full
// body privacy scan.
func ValidateFilePayloadDoc(ctx context.Context, doc *ojson.Doc, originals ...[]byte) error {
	if doc == nil {
		return nil
	}
	if FileRequestFromContext(ctx) != nil {
		return ValidateFilePayload(ctx, doc.Bytes())
	}
	for _, original := range originals {
		if bytes.Contains(original, []byte(`"file_id"`)) || bytes.Contains(original, []byte(`"source"`)) ||
			bytes.Contains(original, []byte("__cpa_hosted_files")) || bytes.Contains(original, []byte("cpa-files.invalid")) {
			return ValidateFilePayload(ctx, doc.Bytes())
		}
	}
	if doc.Len() <= 1<<20 ||
		PayloadOverridesPathOrDescendant(ctx, "input") ||
		PayloadOverridesPathOrDescendant(ctx, "messages") ||
		PayloadOverridesPathOrDescendant(ctx, "contents") ||
		PayloadOverridesPathOrDescendant(ctx, "content") {
		return ValidateFilePayload(ctx, doc.Bytes())
	}
	if docContainsLocalFileReference(doc) {
		return fmt.Errorf("final payload contains unresolved proxy file reference")
	}
	return nil
}

// RejectCodexWebsocketFileReferencesBytes rejects any hosted file reference on
// websocket transport, including escaped JSON keys, without full serialization.
func RejectCodexWebsocketFileReferencesBytes(body []byte) error {
	if !json.Valid(body) {
		return nil
	}
	if rejectCodexWebsocketFileReferencesBody(body) {
		return fmt.Errorf("hosted screenshot files require HTTP Responses")
	}
	return nil
}

func bodyContainsLocalFileReference(body []byte) bool {
	if bytes.Contains(body, []byte(PrototypeFilePrefix)) {
		return true
	}
	return anthropicLocalFileIDSearch.FindIndex(body) != nil
}

func collectHostedImageIDs(value ojson.Result, ids *[]string) error {
	if value.IsArray() {
		for _, child := range value.Array() {
			if err := collectHostedImageIDs(child, ids); err != nil {
				return err
			}
		}
		return nil
	}
	if !value.IsObject() {
		return nil
	}
	switch value.Get("type").String() {
	case "input_image":
		if err := collectHostedFileIDFromObject(value, ids); err != nil {
			return err
		}
	case "file":
		if value.Get("file_id").Exists() {
			if err := collectHostedFileIDFromObject(value, ids); err != nil {
				return err
			}
		}
	case "image":
		if value.Get("source.type").String() == "file" {
			if err := collectHostedFileIDFromObject(value.Get("source"), ids); err != nil {
				return err
			}
		}
	}
	var walkErr error
	value.ForEach(func(_, child ojson.Result) bool {
		if !child.IsObject() && !child.IsArray() {
			return true
		}
		walkErr = collectHostedImageIDs(child, ids)
		return walkErr == nil
	})
	return walkErr
}

func collectHostedFileIDFromObject(value ojson.Result, ids *[]string) error {
	id := value.Get("file_id")
	if !id.Exists() {
		return nil
	}
	if id.Type != ojson.String || strings.TrimSpace(id.String()) == "" {
		return fmt.Errorf("input_image.file_id must be a nonempty string")
	}
	if value.Get("image_url").Exists() {
		return fmt.Errorf("input_image cannot combine file_id and image_url")
	}
	*ids = append(*ids, id.String())
	return nil
}

type localFileReferenceScanner struct {
	tail   []byte
	window []byte
	found  bool
}

func (s *localFileReferenceScanner) Write(chunk []byte) (int, error) {
	if s.found || len(chunk) == 0 {
		return len(chunk), nil
	}
	if bytes.Contains(chunk, []byte(PrototypeFilePrefix)) {
		s.found = true
		return len(chunk), nil
	}
	const keep = 192
	s.window = append(s.window[:0], s.tail...)
	head := chunk
	if len(head) > keep {
		head = head[:keep]
	}
	s.window = append(s.window, head...)
	if anthropicLocalFileIDSearch.FindIndex(s.window) != nil || anthropicLocalFileIDSearch.FindIndex(chunk) != nil {
		s.found = true
		return len(chunk), nil
	}
	if len(chunk) >= keep {
		s.tail = append(s.tail[:0], chunk[len(chunk)-keep:]...)
	} else {
		next := make([]byte, 0, keep)
		next = append(next, s.tail...)
		next = append(next, chunk...)
		if len(next) > keep {
			next = next[len(next)-keep:]
		}
		s.tail = next
	}
	return len(chunk), nil
}

func docContainsLocalFileReference(doc *ojson.Doc) bool {
	if doc == nil {
		return false
	}
	scanner := &localFileReferenceScanner{}
	_, _ = doc.WriteTo(scanner)
	return scanner.found
}
