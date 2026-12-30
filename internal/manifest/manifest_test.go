package manifest

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestManifestSecretFuncPrecedenceAndNoEnvLeak(t *testing.T) {
	const secretMarker = "tla_test_secret_marker_999"
	m := &Manifest{
		ID:     "channel-east",
		Kind:   KindModel,
		Name:   "East",
		Supply: map[string]any{"api_key": map[string]any{"secret": true}},
		SecretFunc: func(field string) string {
			if field == "api_key" {
				return secretMarker
			}
			return ""
		},
	}

	if got := m.Secret("api_key"); got != secretMarker {
		t.Fatalf("Secret(api_key) = %q, want %q", got, secretMarker)
	}
	if miss := m.MissingSecrets(); len(miss) != 0 {
		t.Fatalf("expected no missing secrets when SecretFunc resolves api_key, got %v", miss)
	}

	// Ensure resolved secret never leaked into process environment.
	for _, kv := range os.Environ() {
		if strings.Contains(kv, secretMarker) {
			t.Fatalf("secret leaked into process environment: %s", kv)
		}
	}

	// Ensure SecretFunc and its return value are excluded from JSON and YAML serialization.
	jb, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	yb, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(jb), secretMarker) || strings.Contains(string(yb), secretMarker) {
		t.Fatal("secret marker leaked in serialized manifest")
	}

	// MissingSecrets still flags unset fields when neither SecretFunc nor env supplies them.
	empty := ""
	m.SecretFunc = nil
	m.APIKeyEnv = &empty
	if miss := m.MissingSecrets(); len(miss) != 1 || miss[0] != "api_key" {
		t.Fatalf("expected missing api_key when APIKeyEnv is empty and no SecretFunc, got %v", miss)
	}
}
