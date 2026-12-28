package catalog

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// free_models.json lists the free models whose name does not say so, with the
// page that does. An entry without models is for every model of the provider.
// scripts/gen_catalog_snapshot.py reads the same file.
//
//go:embed free_models.json
var freeModelsJSON []byte

type freeProvider struct {
	Why    string   `json:"why"`
	Source string   `json:"source"`
	Models []string `json:"models"`
}

var freeProviders = sync.OnceValue(func() map[string]freeProvider {
	var out map[string]freeProvider
	if err := json.Unmarshal(freeModelsJSON, &out); err != nil {
		panic("catalog: free_models.json: " + err.Error())
	}
	return out
})

var namedFree = regexp.MustCompile(`(^|[^a-z])free($|[^a-z])`)

// DeclaredFree reports whether a price of zero is the price of a model. Price
// lists also have a zero for a fee in another unit, such as a song or a second
// of video, for a router, and for a price they do not know. So a zero counts only
// when the name of the model or free_models.json declares it.
func DeclaredFree(provider, model string) bool {
	if namedFree.MatchString(strings.ToLower(model)) {
		return true
	}
	listed, ok := freeProviders()[provider]
	return ok && (len(listed.Models) == 0 || slices.Contains(listed.Models, model))
}

// dropUndeclaredZeros applies DeclaredFree to a synced catalog. A provider that
// the bundled catalog does not have is the operator's own and is taken as it is.
func dropUndeclaredZeros(raw map[string]apiProvider) {
	for providerID := range loadEmbeddedTemplate().providers {
		for modelID, m := range raw[providerID].Models {
			if isZero(m.Cost.Input) && isZero(m.Cost.Output) && len(m.Prices) == 0 && !DeclaredFree(providerID, modelID) {
				m.Cost = apiModel{}.Cost
				raw[providerID].Models[modelID] = m
			}
		}
	}
}

func isZero(price *float64) bool { return price != nil && *price == 0 }
