package catalog

import (
	"slices"
	"strings"
)

// Endpoint kinds through which a provider serves a model.
const (
	EndpointText       = "text"
	EndpointEmbeddings = "embeddings"
	EndpointRerank     = "rerank"
	EndpointAudio      = "audio"
	EndpointImages     = "images"
	EndpointVideo      = "video"
	EndpointRealtime   = "realtime"
)

type overlayEndpointRule struct {
	Endpoint    string   `json:"endpoint"`
	ContainsAny []string `json:"contains_any,omitempty"`
	PrefixesAny []string `json:"prefixes_any,omitempty"`
	SuffixesAny []string `json:"suffixes_any,omitempty"`
}

// ModelTraits is what a provider directory or the catalog states about one model.
type ModelTraits struct {
	ID, Name  string
	ModelType string
	Output    []string // output modalities; empty when not stated
	Declared  []string // endpoint types the provider lists for the model
}

// declaredEndpoints maps the endpoint types that relays list to endpoint kinds.
var declaredEndpoints = map[string]string{
	"openai": EndpointText, "openai-response": EndpointText, "anthropic": EndpointText, "gemini": EndpointText,
	"embeddings": EndpointEmbeddings, "jina-rerank": EndpointRerank,
	"image-generation": EndpointImages, "openai-video": EndpointVideo,
}

var outputEndpoints = map[string]string{
	"text": EndpointText, "embedding": EndpointEmbeddings, "embeddings": EndpointEmbeddings, "rerank": EndpointRerank,
	"audio": EndpointAudio, "speech": EndpointAudio, "transcription": EndpointAudio,
	"image": EndpointImages, "video": EndpointVideo,
}

// EndpointKinds reports the kinds of endpoint that serve a model. Directories do
// not mark realtime sessions, and some list image generators as chat models, so
// the declarative endpoint rules come first. A type the provider lists comes
// next, then the output modalities, then the model type.
func (c *Catalog) EndpointKinds(m ModelTraits) []string {
	rules := builtinOverlays()
	if c != nil {
		c.mu.RLock()
		if active := c.activeOverlaysLocked(); len(active.EndpointRules) > 0 {
			rules = active
		}
		c.mu.RUnlock()
	}
	id := strings.ToLower(cleanRelayModelSlugWithRules(m.ID, rules))
	slug := id[strings.LastIndex(id, "/")+1:]
	name := strings.ToLower(m.Name)
	for _, r := range rules.EndpointRules {
		if matchesAnyPrefix(slug, r.PrefixesAny) || matchesAnySuffix(slug, r.SuffixesAny) ||
			matchesAnyContains(slug, r.ContainsAny) || matchesAnyContains(name, r.ContainsAny) {
			return []string{r.Endpoint}
		}
	}
	// Relays list a text type for models they know nothing about, so only a
	// list without one is conclusive.
	if kinds := endpointKindsOf(m.Declared, declaredEndpoints); len(kinds) > 0 && !slices.Contains(kinds, EndpointText) {
		return kinds
	}
	modelType := strings.ToLower(strings.TrimSpace(m.ModelType))
	if modelType == "" {
		modelType = inferModelTypeWithRules(m.ID, &Modalities{Output: m.Output}, rules)
	}
	switch modelType {
	case ModelTypeEmbedding:
		return []string{EndpointEmbeddings}
	case ModelTypeRerank:
		return []string{EndpointRerank}
	case ModelTypeAudio:
		return []string{EndpointAudio}
	}
	if kinds := endpointKindsOf(m.Output, outputEndpoints); len(kinds) > 0 {
		return kinds
	}
	if modelType == ModelTypeImage {
		return []string{EndpointImages}
	}
	return []string{EndpointText}
}

func endpointKindsOf(values []string, known map[string]string) []string {
	var kinds []string
	for _, v := range values {
		if kind := known[strings.ToLower(strings.TrimSpace(v))]; kind != "" && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}
