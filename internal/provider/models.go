package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
)

const (
	maxCatalogModels = 1000
	maxCatalogBytes  = 8 << 20
)

var (
	ErrNoModelCatalog    = errors.New("this provider has no supported model catalog; enter the deployment ID manually")
	ErrCatalogCredential = errors.New("the provider catalog credential is not configured")
	// ErrCatalogRateLimited means the provider answered a directory read with HTTP 429.
	ErrCatalogRateLimited = errors.New("the provider rate-limited the model catalog request; try again later")

	errCatalogAddress = errors.New("the official model catalog address is invalid")
	errCatalogInvalid = errors.New("the provider did not return a valid model catalog")
)

type ModelList struct {
	Models    []string `json:"models"`
	Truncated bool     `json:"truncated"`
	// Cards carries live directory metadata when the provider exposes it. A
	// price is taken from a list only when the provider documents it there.
	Cards map[string]ModelCard `json:"cards,omitempty"`
}

// ModelCard is the account-live metadata for one upstream model. Pointer and
// slice fields stay nil when the provider did not state them: unknown is not
// false, zero or empty.
type ModelCard struct {
	Name                       string   `json:"name,omitempty"`
	ModelType                  string   `json:"model_type,omitempty"`
	Context                    int      `json:"context,omitempty"`
	MaxInput                   int      `json:"max_input,omitempty"`
	MaxOutput                  int      `json:"max_output,omitempty"`
	Reasoning                  *bool    `json:"reasoning,omitempty"`
	ToolCall                   *bool    `json:"tool_call,omitempty"`
	StructuredOutput           *bool    `json:"structured_output,omitempty"`
	WebSearch                  *bool    `json:"web_search,omitempty"`
	InputModalities            []string `json:"input_modalities,omitempty"`
	OutputModalities           []string `json:"output_modalities,omitempty"`
	EndpointTypes              []string `json:"endpoint_types,omitempty"`
	Retired                    bool     `json:"retired,omitempty"`
	OfflineAt                  string   `json:"offline_at,omitempty"`
	SuggestedInputMicrosPer1M  *int64   `json:"suggested_input_microdollars_per_1m,omitempty"`
	SuggestedOutputMicrosPer1M *int64   `json:"suggested_output_microdollars_per_1m,omitempty"`
	SuggestedRateSource        string   `json:"suggested_rate_source,omitempty"`
	// Price is what the list states, when the provider documents its form.
	// PriceStated without a Price means that the statement was not understood.
	Price       *catalog.CardCurrencyPrice `json:"-"`
	PriceStated bool                       `json:"-"`
}

// ListModels reads a bounded, account-authenticated directory. Only a registry
// ID is accepted so channel URLs and arbitrary credential names cannot reach it.
func ListModels(ctx context.Context, id, proxy string, do Transport) (ModelList, error) {
	return ListModelsWithCredential(ctx, id, proxy, "", "", do)
}

// ListModelsWithCredential reads a bounded model directory using an explicit
// transient/resolved credential or base URL override when provided, falling back
// to the preset's official catalog URL and environment credential.
func ListModelsWithCredential(ctx context.Context, id, proxy, credential, baseURLOverride string, do Transport) (ModelList, error) {
	supplier, ok := Lookup(id)
	if !ok {
		if baseURLOverride == "" {
			return ModelList{}, ErrNoModelCatalog
		}
		supplier = &Definition{probeRelays: true} // a custom compatible address
	}
	if supplier.catalogDisabled {
		return ModelList{}, ErrNoModelCatalog
	}
	catalogURL := supplier.CatalogURL
	if baseURLOverride != "" {
		catalogURL = supplier.catalogURLForBase(baseURLOverride)
	} else if !supplier.ModelCatalog {
		return ModelList{}, ErrNoModelCatalog
	}
	// 未替换的模板占位符不得触发无效的外部目录请求。
	if catalogURL == "" || strings.Contains(catalogURL, "{") {
		return ModelList{}, ErrNoModelCatalog
	}

	env := supplier.CredentialEnv
	if region := supplier.regionForBase(baseURLOverride); region != nil {
		env = region.CredentialEnv
	}
	channel := &manifest.Manifest{ProxyProfile: proxy}
	key := strings.TrimSpace(credential)
	if key != "" {
		channel.SecretFunc = func(field string) string {
			if field == "api_key" {
				return key
			}
			return ""
		}
	} else if env != "" {
		channel.APIKeyEnv = &env
		key = channel.Secret("api_key")
		if key == "" {
			return ModelList{}, fmt.Errorf("%w: set %s on the gateway", ErrCatalogCredential, env)
		}
		if err := CheckCredentialOrigin(env, catalogURL); err != nil {
			return ModelList{}, err
		}
	} else if ok {
		return ModelList{}, ErrCatalogCredential
	}

	source := supplier.source()
	ctx, cancel := context.WithTimeout(ctx, source.budget())
	defer cancel()
	return source.list(ctx, directoryQuery{supplier: *supplier, base: baseURLOverride, url: catalogURL, key: key, channel: channel, do: do})
}

func (d Definition) source() directory {
	if d.directory != nil {
		return d.directory
	}
	return compatibleDirectory{}
}

func (d Definition) catalogURLForBase(baseURL string) string {
	return d.source().address(d, baseURL)
}

func catalogURLForOverride(baseURL, catalogAuth string) string {
	sanitized := SanitizeEndpointBaseURL(baseURL)
	u, err := url.Parse(strings.TrimSpace(sanitized))
	if err != nil {
		return strings.TrimRight(baseURL, "/") + "/models"
	}
	p := strings.TrimRight(u.Path, "/")
	if catalogAuth == "anthropic" {
		if strings.HasSuffix(p, "/v1") {
			u.Path = p + "/models"
		} else {
			u.Path = p + "/v1/models"
		}
		return u.String()
	}
	if p == "" {
		u.Path = "/v1/models"
	} else {
		u.Path = p + "/models"
	}
	return u.String()
}

// ProtocolEndpointsForBase returns the native protocol bases that apply to a
// connection base, honoring regional endpoints. Workspace templates are
// returned unsubstituted; the caller binds them to the connection's own host.
// An unregistered provider returns nil (custom compatible defaults apply).
func ProtocolEndpointsForBase(id, baseURL string) map[string]string {
	vendor, ok := Lookup(id)
	if !ok {
		return nil
	}
	if region := vendor.regionForBase(baseURL); region != nil {
		return maps.Clone(region.Endpoints)
	}
	return maps.Clone(vendor.endpoints)
}

// CatalogURLForConnection resolves the catalog address a stored connection
// base should use, honoring workspace templates, regional endpoints and
// custom compatible relays. An empty result means no safe catalog target.
func CatalogURLForConnection(id, baseURL string) string {
	if strings.TrimSpace(baseURL) == "" {
		return ""
	}
	if vendor, ok := Lookup(id); ok {
		return vendor.catalogURLForBase(baseURL)
	}
	return catalogURLForOverride(baseURL, "")
}

// CatalogOverrideForConnection reports the base URL override a stored
// connection must pass for catalog discovery, or "" when the preset's
// official catalog URL already applies unchanged.
func CatalogOverrideForConnection(id, baseURL string) string {
	if strings.TrimSpace(baseURL) == "" {
		return ""
	}
	vendor, ok := Lookup(id)
	if !ok {
		return baseURL
	}
	if strings.Contains(vendor.CatalogURL, "{") {
		return baseURL
	}
	if region := vendor.regionForBase(baseURL); region != nil && region.catalogURL != "" {
		return baseURL
	}
	return ""
}

// AllowsCatalogOrigin reports whether a stored official endpoint of providerID
// authorizes reading its paired official catalog target (for example, pairing
// an official regional runtime origin with the same region's control-plane catalog).
func AllowsCatalogOrigin(providerID, endpointURL, targetURL string) bool {
	if !IsOfficialHost(providerID, endpointURL) {
		return false
	}
	official := CatalogURLForConnection(providerID, endpointURL)
	return official != "" && matchesHTTPSOrigin(official, targetURL)
}
