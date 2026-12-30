package gateway

import "github.com/caoergou/tollarch/internal/catalog"

// routedEndpointKinds are the kinds of provider endpoint that managed routes can
// call. /v1/images/generations is served by tool vendors, never by a route.
var routedEndpointKinds = map[string]bool{
	catalog.EndpointText:       true, // chat completions, responses, messages, gemini, decisions
	catalog.EndpointEmbeddings: true,
	catalog.EndpointRerank:     true,
	catalog.EndpointAudio:      true, // speech, transcriptions, translations
}

func (g *Gateway) supportsTraits(traits catalog.ModelTraits) bool {
	for _, kind := range g.Catalog.EndpointKinds(traits) {
		if routedEndpointKinds[kind] {
			return true
		}
	}
	return false
}

func (g *Gateway) supportsModel(card providerModelCard) bool {
	traits := catalog.ModelTraits{ID: card.ID, Name: card.Name, ModelType: card.ModelType, Declared: card.EndpointTypes}
	if card.Modalities != nil {
		traits.Output = card.Modalities.Output
	}
	return g.supportsTraits(traits)
}

type catalogModelView struct {
	catalog.Model
	GatewaySupported bool `json:"gateway_supported"`
}

type catalogEntryView struct {
	catalog.SearchEntry
	Model catalogModelView `json:"model"`
}

type catalogResultView struct {
	catalog.SearchResult
	Models []catalogEntryView `json:"models"`
}

func (g *Gateway) modelCatalogView(found catalog.SearchResult) catalogResultView {
	out := catalogResultView{SearchResult: found, Models: make([]catalogEntryView, 0, len(found.Models))}
	for _, entry := range found.Models {
		traits := catalog.ModelTraits{ID: entry.Model.ID, Name: entry.Model.Name, ModelType: entry.Model.ModelType}
		if entry.Model.Modalities != nil {
			traits.Output = entry.Model.Modalities.Output
		}
		out.Models = append(out.Models, catalogEntryView{SearchEntry: entry,
			Model: catalogModelView{Model: entry.Model, GatewaySupported: g.supportsTraits(traits)}})
	}
	return out
}
