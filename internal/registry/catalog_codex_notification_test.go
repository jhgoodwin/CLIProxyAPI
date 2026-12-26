package registry

import (
	"bytes"
	"testing"
)

func TestCodexCatalogPublicationNotifiesRegistration(t *testing.T) {
	original, _ := GetCodexClientModelsSnapshot()
	t.Cleanup(func() { _, _ = loadCodexClientModelsFromBytes(original, "restore") })
	changed := append([]byte(nil), original...)
	// Whitespace changes advance the snapshot revision, but provider registration
	// is only notified when derived Codex capability metadata changes.
	changed = bytes.TrimSpace(changed)
	changed = append(changed, '\n', ' ')
	if bytes.Equal(changed, original) {
		changed = append(changed, ' ')
	}
	revision := GetCodexClientModelsRevision()
	providers, err := codexCatalogUpdater.publish(changed)
	if err != nil || len(providers) != 0 {
		t.Fatalf("whitespace-only notification %v %v", providers, err)
	}
	if GetCodexClientModelsRevision() != revision+1 {
		t.Fatal("whitespace-only catalog update did not advance revision")
	}
	providers, err = codexCatalogUpdater.publish(changed)
	if err != nil || len(providers) != 0 || GetCodexClientModelsRevision() != revision+1 {
		t.Fatalf("unchanged notification %v %v", providers, err)
	}
}
