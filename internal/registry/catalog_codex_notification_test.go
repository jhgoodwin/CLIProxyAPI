package registry

import (
	"bytes"
	"testing"
)

func TestCodexCatalogPublicationNotifiesRegistration(t *testing.T) {
	original, _ := GetCodexClientModelsSnapshot()
	t.Cleanup(func() { _, _ = loadCodexClientModelsFromBytes(original, "restore") })
	changed := append([]byte(nil), original...)
	// Whitespace changes still advance the snapshot revision and must invalidate
	// derived registration metadata even when runtime catalog behavior is unchanged.
	changed = bytes.TrimSpace(changed)
	changed = append(changed, '\n', ' ')
	if bytes.Equal(changed, original) {
		changed = append(changed, ' ')
	}
	providers, err := codexCatalogUpdater.publish(changed)
	if err != nil || len(providers) != 1 || providers[0] != "codex" {
		t.Fatalf("changed notification %v %v", providers, err)
	}
	providers, err = codexCatalogUpdater.publish(changed)
	if err != nil || len(providers) != 0 {
		t.Fatalf("unchanged notification %v %v", providers, err)
	}
}
