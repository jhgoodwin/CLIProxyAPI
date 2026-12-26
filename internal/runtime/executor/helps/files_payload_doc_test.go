package helps

import (
	"context"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestValidateFilePayloadDocRejectsUnresolvedLocalReference(t *testing.T) {
	doc := ojson.NewDocString(`{"input":[{"type":"input_image","file_id":"file-cpa-unresolved"}]}`)
	if err := ValidateFilePayloadDoc(context.Background(), doc); err == nil {
		t.Fatal("unresolved local file reference in finalized doc was accepted")
	}
	okDoc := ojson.NewDocString(`{"input":[{"type":"input_image","file_id":"file-upstream-123"}]}`)
	if err := ValidateFilePayloadDoc(context.Background(), okDoc); err != nil {
		t.Fatalf("valid upstream file reference rejected: %v", err)
	}
}

func TestValidateFilePayloadDocRejectsLargeCanonicalLocalReference(t *testing.T) {
	localID := "file_" + strings.Repeat("a", 64) + "_" + strings.Repeat("b", 16) + "_" + strings.Repeat("c", 32)
	payload := `{"padding":"` + strings.Repeat("x", 1<<20) + `","input":[{"type":"input_image","file_id":"` + localID + `"}]}`
	doc := ojson.NewDocString(payload)
	if err := ValidateFilePayloadDoc(context.Background(), doc); err == nil {
		t.Fatal("large finalized doc with canonical local file reference was accepted")
	}
}
