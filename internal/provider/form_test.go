package provider

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestServiceAccountKeysGoOnlyToProjectAddresses(t *testing.T) {
	const regional = "https://us-east4-aiplatform.googleapis.com/v1/projects/demo/locations/us-east4/endpoints/openapi"
	const global = "https://aiplatform.googleapis.com/v1/projects/demo/locations/global/endpoints/openapi"
	for _, base := range []string{regional, global, global + "/"} {
		if !AcceptsServiceAccount("google-vertex", base) {
			t.Errorf("refused %s", base)
		}
	}
	for _, base := range []string{
		"https://aiplatform.googleapis.com", "https://us-east4-aiplatform.googleapis.com/v1",
		"http://aiplatform.googleapis.com/v1/projects/demo/locations/global/endpoints/openapi",
		"https://us-east4-aiplatform.googleapis.com.attacker.invalid/v1/projects/demo/locations/us-east4/endpoints/openapi",
		"https://us-east4-aiplatform.googleapis.com/v1/projects/{project}/locations/us-east4/endpoints/openapi",
		"https://us-east4-aiplatform.googleapis.com/v1/projects/../locations/us-east4/endpoints/openapi",
		"https://us-east4-aiplatform.googleapis.com/v1/projects/demo/locations/us-west2/endpoints/openapi",
		"https://us-east4-aiplatform.googleapis.com/v1/projects/demo/locations/us-east4/endpoints/chat",
		global + "?key=mock", global + "#x", "https://generativelanguage.googleapis.com/v1beta",
	} {
		if AcceptsServiceAccount("google-vertex", base) {
			t.Errorf("accepted %s", base)
		}
	}
	for _, id := range []string{"openai", "gemini", "amazon-bedrock", "", "unknown"} {
		if AcceptsServiceAccount(id, global) {
			t.Errorf("%q accepted a service account", id)
		}
	}
	d, _ := Lookup("google-vertex")
	if d.Form == nil || d.Form.ModelPrefix != "google/" || !d.Form.StageEachModel {
		t.Fatalf("vertex form: %+v", d.Form)
	}
}

func TestIAMCredentialsGoOnlyToBedrockRegionalAddresses(t *testing.T) {
	for _, base := range []string{
		"https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1",
		"https://bedrock-runtime.eu-central-1.amazonaws.com/openai/v1/",
		"https://bedrock-runtime.ap-southeast-1.amazonaws.com/openai/v1",
	} {
		if !AcceptsIAMCredential("amazon-bedrock", base) {
			t.Errorf("refused valid Bedrock address %s", base)
		}
	}
	for _, base := range []string{
		"https://bedrock-runtime.{region}.amazonaws.com/openai/v1",
		"http://bedrock-runtime.us-east-1.amazonaws.com/openai/v1",
		"https://bedrock-runtime.us-east-1.amazonaws.com.attacker.invalid/openai/v1",
		"https://bedrock.us-east-1.amazonaws.com/foundation-models",
		"https://api.openai.com/v1",
		"https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1?x=1",
	} {
		if AcceptsIAMCredential("amazon-bedrock", base) {
			t.Errorf("accepted %s", base)
		}
	}
	for _, id := range []string{"openai", "google-vertex", "", "unknown"} {
		if AcceptsIAMCredential(id, "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1") {
			t.Errorf("%q accepted an AWS IAM credential", id)
		}
	}
}

// The console checks the same templates before it sends a key. Its placeholder
// grammar must accept exactly what this package accepts.
func TestConsoleUsesTheSameAddressGrammar(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/pages/vendors/paste-parsers.ts")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`const placeholders: Record<string, string> = \{(.*)\}`).FindSubmatch(raw)
	if line == nil {
		t.Fatal("paste-parsers.ts has no placeholder grammar")
	}
	console := map[string]string{}
	for _, m := range regexp.MustCompile(`(\w+): "([^"]+)"`).FindAllStringSubmatch(string(line[1]), -1) {
		console[m[1]] = m[2]
	}
	samples := []string{"demo", "us-east4", "us-east-1", "ap-southeast-2", "global", "a", "-x", "x-", "Demo", "us-east", "europe-west12", "a.b", "", strings.Repeat("a", 64)}
	for name, grammar := range AddressPlaceholders {
		theirs, ok := console[name]
		if !ok {
			t.Fatalf("console lacks placeholder %s", name)
		}
		ours, other := regexp.MustCompile("^"+grammar+"$"), regexp.MustCompile("^"+theirs+"$")
		for _, s := range samples {
			if ours.MatchString(s) != other.MatchString(s) {
				t.Errorf("%s disagrees on %q", name, s)
			}
		}
	}
	if len(console) != len(AddressPlaceholders) {
		t.Fatalf("placeholder sets differ: %v", console)
	}
}
