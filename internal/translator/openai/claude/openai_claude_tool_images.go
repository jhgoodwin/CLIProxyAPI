package claude

import (
	"github.com/MoeForge/moego/ojson"
)

// claudeToolImageRelay keeps each image group associated with its tool result.
// Chat tool messages are text-only; correlation travels in the following user turn.
func claudeToolImageRelay(id string, images [][]byte) [][]byte {
	if len(images) == 0 {
		return nil
	}
	label := ojson.NewDocString(`{"type":"text","text":""}`)
	_ = label.Set("text", "Images from tool result "+id+":")
	return append([][]byte{label.Bytes()}, images...)
}

// nestedClaudeToolContent unwraps content containers, not arbitrary tool data.
// In particular, image source objects and textual JSON outputs remain opaque.
func nestedClaudeToolContent(item ojson.Result) (ojson.Result, bool) {
	if item.IsArray() {
		return item, true
	}
	if item.IsObject() && item.Get("type").String() != "image" && item.Get("type").String() != "text" {
		content := item.Get("content")
		if content.IsArray() || content.IsObject() {
			return content, true
		}
	}
	return ojson.Result{}, false
}
