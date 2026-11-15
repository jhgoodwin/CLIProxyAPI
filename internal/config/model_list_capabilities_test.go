package config

import "testing"

func TestClientModelListCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      bool
	}{
		{"default", "config-version: 8\n", false},
		{"off", "config-version: 8\nclient: {model-list-capabilities: false}\n", false},
		{"on", "config-version: 8\nclient: {model-list-capabilities: true}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateV8Config([]byte(tc.raw)); err != nil {
				t.Fatal(err)
			}
			cfg, err := ParseConfigBytes([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Client.ModelListCapabilities != tc.want {
				t.Fatalf("flag = %v, want %v", cfg.Client.ModelListCapabilities, tc.want)
			}
		})
	}
	if _, err := ParseConfigBytes([]byte("client: {model-list-capabilities: invalid}\n")); err == nil {
		t.Fatal("accepted non-boolean flag")
	}
}
