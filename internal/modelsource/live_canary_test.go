package modelsource

import (
	"os"
	"testing"
)

func TestCanaryOfficialPublicCatalog(t *testing.T) {
	path := os.Getenv("CPA_CANARY_PUBLIC_CATALOG")
	if path == "" {
		t.Skip("explicit public catalog fixture not supplied")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page, err := Decode("openrouter", data)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("validated %d source entries", len(page.Models))
}
