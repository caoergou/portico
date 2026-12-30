package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestCloudVendorPresetShape(t *testing.T) {
	channelIDPattern := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	publicModelPattern := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	for _, tc := range []struct {
		id, name, base, catalogURL string
		regions                    []string
	}{
		{"amazon-bedrock", "AWS Bedrock", bedrockBase, bedrockCatalog, []string{"us-east-1", "us-east-2", "us-west-2", "eu-central-1", "ap-northeast-1"}},
		{"google-vertex", "Google Vertex AI", vertexBase, vertexCatalog, []string{"global", "us-central1", "europe-west4", "asia-northeast1"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			d, ok := Lookup(tc.id)
			if !ok {
				t.Fatalf("missing preset %s", tc.id)
			}
			if d.Name != tc.name || d.Group != groupCloud || d.CredentialEnv != "" || !d.ModelCatalog || d.catalogDisabled || d.CatalogURL != tc.catalogURL {
				t.Fatalf("unexpected %s definition: %+v", tc.id, d)
			}
			if len(d.endpoints) != 1 || d.endpoints["openai-chat"] != tc.base {
				t.Fatalf("unexpected %s endpoints: %v", tc.id, d.endpoints)
			}
			if !slices.Contains(Endpoints("openai-chat"), Endpoint{d.Name, tc.base}) {
				t.Fatalf("%s missing from openai-chat protocol endpoints", tc.id)
			}
			for _, region := range tc.regions {
				if !slices.ContainsFunc(d.Regions, func(r Region) bool { return r.Name == region }) {
					t.Errorf("%s missing region %s", tc.id, region)
				}
			}
			seenChannel := map[string]bool{}
			for _, deployment := range d.Deployments {
				if deployment.CredentialEnv != "" || deployment.Protocol != "openai-chat" {
					t.Errorf("%s deployment must be sealed-only openai-chat: %+v", tc.id, deployment)
				}
				if !channelIDPattern.MatchString(deployment.ChannelID) || seenChannel[deployment.ChannelID] {
					t.Errorf("%s invalid or duplicate channel ID %q", tc.id, deployment.ChannelID)
				}
				seenChannel[deployment.ChannelID] = true
				if !publicModelPattern.MatchString(deployment.PublicModel) {
					t.Errorf("%s invalid public model %q", tc.id, deployment.PublicModel)
				}
				if _, err := url.Parse(resolveTestTemplates(deployment.BaseURL)); err != nil {
					t.Errorf("%s deployment base URL invalid after template resolution: %v", tc.id, err)
				}
			}
			if supplier, catalogID := IdentifyEndpoint(resolveTestTemplates(d.Deployments[0].BaseURL)); supplier != tc.id || catalogID != tc.id {
				t.Errorf("%s deployment identified as (%q, %q)", tc.id, supplier, catalogID)
			}
		})
	}
}

func TestCloudVendorOriginBoundaries(t *testing.T) {
	for _, tc := range []struct {
		id       string
		accepted []string
		rejected []string
	}{
		{
			id: "amazon-bedrock",
			accepted: []string{
				"https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1",
				"https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1/chat/completions",
				"https://bedrock-runtime.eu-central-1.amazonaws.com/openai/v1",
				"https://bedrock-runtime.ap-northeast-1.amazonaws.com/openai/v1",
				"https://bedrock-runtime.eu-west-3.amazonaws.com/openai/v1",
				"https://BEDROCK-RUNTIME.US-EAST-1.AMAZONAWS.COM:443/openai/v1",
			},
			rejected: []string{
				"https://bedrock-runtime.{region}.amazonaws.com/openai/v1",
				"http://bedrock-runtime.us-east-1.amazonaws.com/openai/v1",
				"https://bedrock-runtime.us-east-1.amazonaws.com:444/openai/v1",
				"https://user@bedrock-runtime.us-east-1.amazonaws.com/openai/v1",
				"https://bedrock-runtime.us-east-1.amazonaws.com.evil.example/openai/v1",
				"https://bedrock-runtime.evil.amazonaws.com/openai/v1",
				"https://bedrock-runtime.us-east-1a.amazonaws.com/openai/v1",
				"https://bedrock-runtime.a.b.amazonaws.com/openai/v1",
				"https://bedrock-runtime.amazonaws.com/openai/v1",
				"https://bedrock.us-east-1.amazonaws.com/openai/v1",
				"https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/endpoints/openapi",
			},
		},
		{
			id: "google-vertex",
			accepted: []string{
				"https://us-central1-aiplatform.googleapis.com/v1/projects/test-project-123456/locations/us-central1/endpoints/openapi",
				"https://europe-west4-aiplatform.googleapis.com/v1/projects/another-project/locations/europe-west4/endpoints/openapi",
				"https://asia-northeast1-aiplatform.googleapis.com/v1/projects/p/locations/asia-northeast1/endpoints/openapi",
				"https://southamerica-east1-aiplatform.googleapis.com/v1/projects/p/locations/southamerica-east1/endpoints/openapi",
				"https://aiplatform.googleapis.com/v1/projects/test-project-123456/locations/global/endpoints/openapi",
				"https://US-CENTRAL1-AIPLATFORM.GOOGLEAPIS.COM:443/v1/projects/p/locations/us-central1/endpoints/openapi",
			},
			rejected: []string{
				"https://{location}-aiplatform.googleapis.com/v1/projects/{project}/locations/{location}/endpoints/openapi",
				"http://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/endpoints/openapi",
				"https://us-central1-aiplatform.googleapis.com:444/v1/projects/p/locations/us-central1/endpoints/openapi",
				"https://user@us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/endpoints/openapi",
				"https://us-central1-aiplatform.googleapis.com.evil.example/v1/projects/p/locations/us-central1/endpoints/openapi",
				"https://evil-aiplatform.googleapis.com/v1/projects/p/locations/evil/endpoints/openapi",
				"https://us-central1-a-aiplatform.googleapis.com/v1/projects/p/locations/us-central1-a/endpoints/openapi",
				"https://aiplatform.googleapis.com.evil.example/v1/projects/p/locations/global/endpoints/openapi",
				"https://generativelanguage.googleapis.com/v1beta/openai",
				"https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1",
			},
		},
	} {
		t.Run(tc.id, func(t *testing.T) {
			reserved := reservedCredentialEnvName(tc.id)
			for _, raw := range tc.accepted {
				if supplier, catalogID := IdentifyEndpoint(raw); supplier != tc.id || catalogID != tc.id {
					t.Errorf("IdentifyEndpoint(%q) = (%q, %q); want (%s, %s)", raw, supplier, catalogID, tc.id, tc.id)
				}
				// 保留的自然环境变量名对任何地址（含本预设官方源）一律拒绝。
				if err := CheckCredentialOrigin(reserved, raw); !errors.Is(err, ErrCredentialOrigin) {
					t.Errorf("reserved env %s accepted %q: %v", reserved, raw, err)
				}
			}
			for _, raw := range tc.rejected {
				if supplier, _ := IdentifyEndpoint(raw); supplier == tc.id {
					t.Errorf("IdentifyEndpoint(%q) wrongly accepted as %s", raw, tc.id)
				}
				if err := CheckCredentialOrigin(reserved, raw); !errors.Is(err, ErrCredentialOrigin) {
					t.Errorf("reserved env %s accepted %q: %v", reserved, raw, err)
				}
			}
		})
	}
}

func TestCloudVendorTemplateLabelsStayBounded(t *testing.T) {
	// {region}/{location} 模板只接受对应云厂商的命名形状，超长或注入标签一律拒绝。
	for _, raw := range []string{
		"https://bedrock-runtime." + strings.Repeat("a", 70) + "-east-1.amazonaws.com/openai/v1",
		"https://bedrock-runtime.us-east-1.evil.amazonaws.com/openai/v1",
		"https://" + strings.Repeat("a", 70) + "-aiplatform.googleapis.com/v1/projects/p/locations/x/endpoints/openapi",
		"https://us-central1.evil-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/endpoints/openapi",
	} {
		if supplier, _ := IdentifyEndpoint(raw); supplier != "" {
			t.Errorf("IdentifyEndpoint(%q) = %q; want no supplier", raw, supplier)
		}
	}
}

func TestCloudVendorUnsubstitutedOrInvalidBaseSendsNoRequest(t *testing.T) {
	for _, tc := range []struct {
		id, cred, base string
		wantErr        error
	}{
		{"amazon-bedrock", "test-key", "", ErrNoModelCatalog},
		{"amazon-bedrock", "test-key", "https://bedrock-runtime.{region}.amazonaws.com/openai/v1", ErrNoModelCatalog},
		{"amazon-bedrock", "test-key", "https://custom.example/openai/v1", ErrNoModelCatalog},
		{"amazon-bedrock", "", "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1", ErrCatalogCredential},
		{"google-vertex", "test-key", "", ErrNoModelCatalog},
		{"google-vertex", "test-key", "https://{location}-aiplatform.googleapis.com/v1/projects/{project}/locations/{location}/endpoints/openapi", ErrNoModelCatalog},
		{"google-vertex", "test-key", "https://custom.example/v1", ErrNoModelCatalog},
		{"google-vertex", "", "https://us-central1-aiplatform.googleapis.com/v1/projects/test-project-123456/locations/us-central1/endpoints/openapi", ErrCatalogCredential},
	} {
		_, err := ListModelsWithCredential(context.Background(), tc.id, "direct", tc.cred, tc.base,
			func(*manifest.Manifest, *http.Request) (*http.Response, error) {
				t.Fatalf("%s sent unexpected catalog request for base %q", tc.id, tc.base)
				return nil, nil
			})
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("%s base %q cred %q: got %v; want %v", tc.id, tc.base, tc.cred, err, tc.wantErr)
		}
	}
}

func TestBedrockLiveModelCatalogSigV4AndInferenceProfiles(t *testing.T) {
	creds := AWSIAMCredentials{
		AccessKeyID:     "ASIA" + strings.Repeat("G", 16),
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
		SessionToken:    "AQoDYXdzEJr//bedrock-catalog-session==",
	}
	rawCred, err := json.Marshal(map[string]string{
		"access_key_id":     creds.AccessKeyID,
		"secret_access_key": creds.SecretAccessKey,
		"session_token":     creds.SessionToken,
	})
	if err != nil {
		t.Fatal(err)
	}

	var calls []string
	do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != "bedrock.us-west-2.amazonaws.com" {
			t.Fatalf("unexpected bedrock catalog request: %s %s", r.Method, r.URL)
		}
		verifyTestSigV4(t, r, creds, "us-west-2", "bedrock")
		calls = append(calls, r.URL.RequestURI())
		switch r.URL.Path {
		case "/foundation-models":
			return catalogResponse(http.StatusOK, `{
				"modelSummaries": [
					{
						"modelId": "anthropic.claude-sonnet-4-6",
						"modelName": "Claude Sonnet 4.6",
						"inputModalities": ["TEXT", "IMAGE"],
						"outputModalities": ["TEXT"],
						"inferenceTypesSupported": ["ON_DEMAND", "INFERENCE_PROFILE"],
						"modelLifecycle": {"status": "ACTIVE"}
					},
					{
						"modelId": "openai.gpt-oss-120b-1:0",
						"modelName": "GPT OSS 120B",
						"inputModalities": ["TEXT"],
						"outputModalities": ["TEXT"],
						"inferenceTypesSupported": ["ON_DEMAND"],
						"modelLifecycle": {"status": "ACTIVE"}
					},
					{
						"modelId": "anthropic.claude-v2",
						"modelName": "Claude v2 Legacy",
						"inferenceTypesSupported": ["ON_DEMAND"],
						"modelLifecycle": {"status": "LEGACY"}
					},
					{
						"modelId": "amazon.titan-provisioned-only",
						"modelName": "Provisioned Only",
						"inferenceTypesSupported": ["PROVISIONED"],
						"modelLifecycle": {"status": "ACTIVE"}
					}
				]
			}`), nil
		case "/inference-profiles":
			switch r.URL.Query().Get("nextToken") {
			case "":
				if r.URL.Query().Get("maxResults") != "100" {
					t.Fatalf("unexpected inference-profiles query: %s", r.URL.RawQuery)
				}
				return catalogResponse(http.StatusOK, `{
					"inferenceProfileSummaries": [
						{"inferenceProfileId": "us.anthropic.claude-sonnet-4-6", "inferenceProfileName": "US Claude Sonnet 4.6", "status": "ACTIVE"},
						{"inferenceProfileId": "us.inactive.profile", "inferenceProfileName": "Inactive", "status": "INACTIVE"}
					],
					"nextToken": "page-2"
				}`), nil
			case "page-2":
				return catalogResponse(http.StatusOK, `{
					"inferenceProfileSummaries": [
						{"inferenceProfileId": "global.anthropic.claude-sonnet-4-6", "inferenceProfileName": "Global Claude Sonnet 4.6", "status": "ACTIVE"}
					]
				}`), nil
			}
		}
		t.Fatalf("unexpected request URI: %s", r.URL.RequestURI())
		return nil, nil
	}

	list, err := ListModelsWithCredential(context.Background(), "amazon-bedrock", "direct", string(rawCred),
		"https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1", do)
	if err != nil {
		t.Fatalf("ListModelsWithCredential: %v", err)
	}
	wantModels := []string{
		"anthropic.claude-sonnet-4-6",
		"openai.gpt-oss-120b-1:0",
		"us.anthropic.claude-sonnet-4-6",
		"global.anthropic.claude-sonnet-4-6",
	}
	if !slices.Equal(list.Models, wantModels) || list.Truncated {
		t.Fatalf("models = %v (truncated=%v); want %v", list.Models, list.Truncated, wantModels)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 control-plane calls, got %v", calls)
	}
	card := list.Cards["anthropic.claude-sonnet-4-6"]
	if card.Name != "Claude Sonnet 4.6" || !slices.Equal(card.InputModalities, []string{"text", "image"}) || !slices.Equal(card.OutputModalities, []string{"text"}) {
		t.Fatalf("unexpected foundation model card: %+v", card)
	}
	profileCard := list.Cards["us.anthropic.claude-sonnet-4-6"]
	if profileCard.Name != "US Claude Sonnet 4.6" {
		t.Fatalf("unexpected inference profile card: %+v", profileCard)
	}

	// If IAM policy only grants bedrock:ListFoundationModels and denies bedrock:ListInferenceProfiles (403),
	// foundation models must still be returned gracefully.
	listOnlyFM, err := ListModelsWithCredential(context.Background(), "amazon-bedrock", "direct", "ABSKBearerKeyExample",
		"https://bedrock-runtime.eu-central-1.amazonaws.com/openai/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer ABSKBearerKeyExample" {
				t.Fatalf("expected bearer header for ABSK key, got %q", r.Header.Get("Authorization"))
			}
			if r.URL.Path == "/inference-profiles" {
				return catalogResponse(http.StatusForbidden, `{"message":"AccessDeniedException"}`), nil
			}
			return catalogResponse(http.StatusOK, `{"modelSummaries":[{"modelId":"anthropic.claude-sonnet-4-6","modelLifecycle":{"status":"ACTIVE"},"inferenceTypesSupported":["ON_DEMAND"]}]}`), nil
		})
	if err != nil || !slices.Equal(listOnlyFM.Models, []string{"anthropic.claude-sonnet-4-6"}) {
		t.Fatalf("foundation-models with 403 inference-profiles: %+v, err=%v", listOnlyFM, err)
	}
}

func TestVertexLiveModelCatalogPaginationAndNormalization(t *testing.T) {
	for _, tc := range []struct {
		name     string
		base     string
		wantHost string
	}{
		{
			name:     "regional",
			base:     "https://europe-west4-aiplatform.googleapis.com/v1/projects/demo-proj-123/locations/europe-west4/endpoints/openapi",
			wantHost: "europe-west4-aiplatform.googleapis.com",
		},
		{
			name:     "global",
			base:     "https://aiplatform.googleapis.com/v1/projects/demo-proj-123/locations/global/endpoints/openapi",
			wantHost: "aiplatform.googleapis.com",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages []string
			do := func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != tc.wantHost || r.URL.Path != "/v1beta1/publishers/google/models" {
					t.Fatalf("unexpected vertex catalog URL: %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer ya29.vertex-catalog-token" {
					t.Fatalf("unexpected vertex Authorization: %q", r.Header.Get("Authorization"))
				}
				tok := r.URL.Query().Get("pageToken")
				pages = append(pages, tok)
				switch tok {
				case "":
					return catalogResponse(http.StatusOK, `{
						"publisherModels": [
							{"name": "publishers/google/models/gemini-2.5-pro"},
							{"name": "publishers/google/models/gemini-2.5-flash"}
						],
						"nextPageToken": "cursor-2"
					}`), nil
				case "cursor-2":
					return catalogResponse(http.StatusOK, `{
						"publisherModels": [
							{"name": "publishers/google/models/gemini-3.1-pro-preview"},
							{"name": "publishers/google/models/gemini-2.5-pro"}
						]
					}`), nil
				default:
					t.Fatalf("unexpected pageToken %q", tok)
					return nil, nil
				}
			}
			list, err := ListModelsWithCredential(context.Background(), "google-vertex", "direct", "ya29.vertex-catalog-token", tc.base, do)
			if err != nil {
				t.Fatalf("ListModelsWithCredential: %v", err)
			}
			want := []string{"google/gemini-2.5-pro", "google/gemini-2.5-flash", "google/gemini-3.1-pro-preview"}
			if !slices.Equal(list.Models, want) || list.Truncated {
				t.Fatalf("vertex models = %v (truncated=%v); want %v", list.Models, list.Truncated, want)
			}
			if !slices.Equal(pages, []string{"", "cursor-2"}) {
				t.Fatalf("pages = %v", pages)
			}
		})
	}
}

func TestCloudVendorCatalogFallbackMatches(t *testing.T) {
	directory := catalog.NewEmbedded()
	for _, tc := range []struct {
		id            string
		wantModel     string
		canonicalFrom func(model string) string
	}{
		{"amazon-bedrock", "openai.gpt-oss-120b-1:0", func(model string) string { return model }},
		{"google-vertex", "gemini-3.1-pro-preview", func(model string) string { return strings.TrimPrefix(model, "google/") }},
	} {
		t.Run(tc.id, func(t *testing.T) {
			result := directory.Search("", tc.id)
			if len(result.Models) == 0 {
				t.Fatalf("embedded catalog has no %s entry for the fallback", tc.id)
			}
			if !result.Truncated {
				t.Errorf("%s fallback should report truncation for a directory larger than the search limit", tc.id)
			}
			for _, entry := range result.Models {
				if entry.ProviderID != tc.id {
					t.Errorf("%s fallback leaked provider %s", tc.id, entry.ProviderID)
				}
			}
			d, _ := Lookup(tc.id)
			for _, deployment := range d.Deployments {
				catalogID := tc.canonicalFrom(deployment.Model)
				model, ok := directory.Lookup(tc.id, catalogID)
				if !ok {
					t.Errorf("%s deployment model %q missing from catalog fallback", tc.id, deployment.Model)
					continue
				}
				if tc.id == "google-vertex" && model.CanonicalID != deployment.Model {
					t.Errorf("vertex catalog canonical %q != upstream model %q", model.CanonicalID, deployment.Model)
				}
			}
			if exact := directory.Search(tc.wantModel, tc.id); !slices.ContainsFunc(exact.Models, func(entry catalog.SearchEntry) bool { return entry.Model.ID == tc.wantModel }) {
				t.Errorf("%s fallback missing expected model %q", tc.id, tc.wantModel)
			}
		})
	}
}
