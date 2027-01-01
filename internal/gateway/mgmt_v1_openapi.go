package gateway

import "net/http"

type openAPIModule struct {
	Paths   map[string]map[string]any
	Schemas map[string]any
}

// buildMgmtV1OpenAPI merges per-module OpenAPI 3.1.0 fragments into the single
// published management API specification.
func buildMgmtV1OpenAPI() map[string]any {
	modules := []openAPIModule{
		openAPIMetaModule(),
		openAPIIntegrationTokensModule(),
		openAPIServicePrincipalsModule(),
		openAPIObsModule(),
	}
	paths := map[string]map[string]any{}
	schemas := map[string]any{
		"ErrorResponse": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"error": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"type":       map[string]any{"type": "string"},
						"message":    map[string]any{"type": "string"},
						"request_id": map[string]any{"type": "string"},
					},
					"required": []string{"type", "message"},
				},
			},
			"required": []string{"error"},
		},
	}
	for _, m := range modules {
		for p, ops := range m.Paths {
			if paths[p] == nil {
				paths[p] = map[string]any{}
			}
			for method, op := range ops {
				paths[p][method] = op
			}
		}
		for name, schema := range m.Schemas {
			schemas[name] = schema
		}
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Tollarch Management API",
			"version":     "1.0.0",
			"description": "Versioned management API for integration tokens and service principals.",
		},
		"paths": paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"integrationToken": map[string]any{
					"type":         "http",
					"scheme":       "bearer",
					"bearerFormat": "pti_",
					"description":  "Scoped management API integration token (rejected on data-plane model routes).",
				},
				"adminSession": map[string]any{
					"type": "apiKey",
					"in":   "cookie",
					"name": "tollarch_session",
				},
			},
			"schemas": schemas,
		},
	}
}

func openAPIMetaModule() openAPIModule {
	return openAPIModule{
		Paths: map[string]map[string]any{
			"/api/v1/openapi.json": {
				"get": map[string]any{
					"operationId": "getMgmtV1OpenAPI",
					"summary":     "Get the merged Management API v1 OpenAPI 3.1 specification.",
					"responses": map[string]any{
						"200": map[string]any{"description": "OpenAPI 3.1 JSON document."},
					},
				},
			},
		},
	}
}

func openAPIIntegrationTokensModule() openAPIModule {
	adminSec := []map[string]any{{"adminSession": []string{}}}
	return openAPIModule{
		Paths: map[string]map[string]any{
			"/api/v1/integration-tokens": {
				"get": map[string]any{
					"operationId": "listIntegrationTokens",
					"summary":     "List integration tokens without secrets.",
					"security":    adminSec,
					"responses": map[string]any{
						"200": map[string]any{"description": "List of integration tokens."},
						"401": map[string]any{"description": "Unauthenticated."},
						"403": map[string]any{"description": "Admin session required."},
					},
				},
				"post": map[string]any{
					"operationId": "createIntegrationToken",
					"summary":     "Create a scoped, rotatable integration token (plaintext returned once).",
					"security":    adminSec,
					"responses": map[string]any{
						"201": map[string]any{"description": "Created token with one-time plaintext secret."},
						"400": map[string]any{"description": "Invalid request."},
						"401": map[string]any{"description": "Unauthenticated."},
						"403": map[string]any{"description": "Admin session required."},
					},
				},
			},
			"/api/v1/integration-tokens/{id}": {
				"get": map[string]any{
					"operationId": "getIntegrationToken",
					"summary":     "Get integration token metadata without secrets.",
					"security":    adminSec,
					"parameters":  []map[string]any{{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
					"responses": map[string]any{
						"200": map[string]any{"description": "Integration token metadata."},
						"404": map[string]any{"description": "Not found."},
					},
				},
				"delete": map[string]any{
					"operationId": "revokeIntegrationToken",
					"summary":     "Revoke an integration token and any overlapping previous secret.",
					"security":    adminSec,
					"parameters":  []map[string]any{{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
					"responses": map[string]any{
						"200": map[string]any{"description": "Revoked token metadata."},
						"404": map[string]any{"description": "Not found."},
					},
				},
			},
			"/api/v1/integration-tokens/{id}/rotate": {
				"post": map[string]any{
					"operationId": "rotateIntegrationToken",
					"summary":     "Rotate an integration token with a zero-downtime grace window for the previous secret.",
					"security":    adminSec,
					"parameters":  []map[string]any{{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}},
					"responses": map[string]any{
						"200": map[string]any{"description": "New plaintext token and updated metadata."},
						"400": map[string]any{"description": "Invalid grace window."},
						"404": map[string]any{"description": "Not found or revoked."},
					},
				},
			},
		},
		Schemas: map[string]any{
			"IntegrationToken": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":               map[string]any{"type": "string"},
					"name":             map[string]any{"type": "string"},
					"prefix":           map[string]any{"type": "string"},
					"prev_prefix":      map[string]any{"type": "string"},
					"prev_expires_at":  map[string]any{"type": "string", "format": "date-time"},
					"scopes":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"principals":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"expires_at":       map[string]any{"type": "string", "format": "date-time"},
					"revoked_at":       map[string]any{"type": "string", "format": "date-time"},
					"created_by":       map[string]any{"type": "string"},
					"created_at":       map[string]any{"type": "string", "format": "date-time"},
					"updated_at":       map[string]any{"type": "string", "format": "date-time"},
					"last_used_at":     map[string]any{"type": "string", "format": "date-time"},
					"revision":         map[string]any{"type": "integer"},
					"rotation_overlap": map[string]any{"type": "boolean"},
				},
				"required": []string{"id", "name", "prefix", "scopes", "principals", "revision", "rotation_overlap"},
			},
		},
	}
}

func openAPIServicePrincipalsModule() openAPIModule {
	sec := []map[string]any{{"integrationToken": []string{}}, {"adminSession": []string{}}}
	idParam := []map[string]any{{"name": "id", "in": "path", "required": true, "schema": map[string]any{"type": "string"}}}
	return openAPIModule{
		Paths: map[string]map[string]any{
			"/api/v1/service-principals": {
				"get": map[string]any{
					"operationId": "listServicePrincipals",
					"summary":     "List service principals visible to the caller.",
					"security":    sec,
					"responses": map[string]any{
						"200": map[string]any{"description": "List of service principals."},
						"401": map[string]any{"description": "Unauthenticated."},
						"403": map[string]any{"description": "Insufficient scope or forbidden credential."},
					},
				},
				"post": map[string]any{
					"operationId": "createServicePrincipal",
					"summary":     "Create a service principal (principal_kind=service).",
					"security":    sec,
					"responses": map[string]any{
						"201": map[string]any{"description": "Created service principal."},
						"400": map[string]any{"description": "Invalid request."},
						"403": map[string]any{"description": "Insufficient scope or grant."},
					},
				},
			},
			"/api/v1/service-principals/{id}": {
				"get": map[string]any{
					"operationId": "getServicePrincipal",
					"summary":     "Get a service principal by ID. Returns 404 for out-of-grant IDs.",
					"security":    sec,
					"parameters":  idParam,
					"responses": map[string]any{
						"200": map[string]any{"description": "Service principal."},
						"404": map[string]any{"description": "Not found or outside token grant."},
					},
				},
				"put": map[string]any{
					"operationId": "updateServicePrincipal",
					"summary":     "Update a service principal at the given revision. Returns 404 for out-of-grant IDs.",
					"security":    sec,
					"parameters":  idParam,
					"responses": map[string]any{
						"200": map[string]any{"description": "Updated service principal."},
						"404": map[string]any{"description": "Not found or outside token grant."},
						"409": map[string]any{"description": "Stale revision."},
					},
				},
			},
			"/api/v1/service-principals/{id}/disable": {
				"post": map[string]any{
					"operationId": "disableServicePrincipal",
					"summary":     "Disable a service principal. Returns 404 for out-of-grant IDs.",
					"security":    sec,
					"parameters":  idParam,
					"responses": map[string]any{
						"200": map[string]any{"description": "Disabled service principal."},
						"404": map[string]any{"description": "Not found or outside token grant."},
						"409": map[string]any{"description": "Stale revision."},
					},
				},
			},
			"/api/v1/service-principals/{id}/enable": {
				"post": map[string]any{
					"operationId": "enableServicePrincipal",
					"summary":     "Re-enable a service principal. Returns 404 for out-of-grant IDs.",
					"security":    sec,
					"parameters":  idParam,
					"responses": map[string]any{
						"200": map[string]any{"description": "Enabled service principal."},
						"404": map[string]any{"description": "Not found or outside token grant."},
						"409": map[string]any{"description": "Stale revision."},
					},
				},
			},
		},
		Schemas: map[string]any{
			"ServicePrincipal": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":       map[string]any{"type": "string"},
					"name":     map[string]any{"type": "string"},
					"kind":     map[string]any{"type": "string", "const": "service"},
					"owner":    map[string]any{"type": "string"},
					"groups":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"disabled": map[string]any{"type": "boolean"},
					"revision": map[string]any{"type": "integer"},
				},
				"required": []string{"id", "name", "kind", "owner", "groups", "disabled", "revision"},
			},
		},
	}
}

func openAPIObsModule() openAPIModule {
	sec := []map[string]any{{"integrationToken": []string{}}, {"adminSession": []string{}}}
	sharedParams := []map[string]any{
		{"name": "principal", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Filter by principal (user or service principal ID)."},
		{"name": "key_id", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Filter by key ID (never pass plaintext keys)."},
		{"name": "external_id", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Filter by key external_id."},
		{"name": "model", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Filter by requested or upstream model."},
		{"name": "channel", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Filter by channel ID."},
		{"name": "status", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Filter by ledger status (e.g. pending, ok, succeeded, failed)."},
		{"name": "from", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Inclusive start time (YYYY-MM-DD or RFC 3339)."},
		{"name": "to", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Exclusive end time (YYYY-MM-DD or RFC 3339)."},
	}
	reqParams := append(append([]map[string]any{}, sharedParams...),
		map[string]any{"name": "cursor", "in": "query", "schema": map[string]any{"type": "string"}, "description": "Opaque cursor returned by the previous page for stable incremental pulls."},
		map[string]any{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 500, "default": 100}},
	)
	return openAPIModule{
		Paths: map[string]map[string]any{
			"/api/v1/requests": {
				"get": map[string]any{
					"operationId": "listRequests",
					"summary":     "Query ledger requests with stable opaque cursor pagination, strictly trimmed to caller grant.",
					"security":    sec,
					"parameters":  reqParams,
					"responses": map[string]any{
						"200": map[string]any{"description": "Page of ledger request records with next_cursor and has_more."},
						"400": map[string]any{"description": "Invalid query parameter, cursor, or forbidden plaintext key parameter."},
						"401": map[string]any{"description": "Unauthenticated."},
						"403": map[string]any{"description": "Insufficient scope or forbidden credential."},
					},
				},
			},
			"/api/v1/usage": {
				"get": map[string]any{
					"operationId": "getUsage",
					"summary":     "Query aggregated usage matching the same filters and caller grant as /api/v1/requests.",
					"security":    sec,
					"parameters":  sharedParams,
					"responses": map[string]any{
						"200": map[string]any{"description": "Aggregated request counts, token counts, and currency totals."},
						"400": map[string]any{"description": "Invalid query parameter or forbidden plaintext key parameter."},
						"401": map[string]any{"description": "Unauthenticated."},
						"403": map[string]any{"description": "Insufficient scope or forbidden credential."},
					},
				},
			},
		},
		Schemas: map[string]any{
			"RequestRecord": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":                  map[string]any{"type": "string"},
					"request_id":          map[string]any{"type": "string"},
					"principal":           map[string]any{"type": "string"},
					"principal_kind":      map[string]any{"type": "string"},
					"key_id":              map[string]any{"type": "string"},
					"external_id":         map[string]any{"type": "string"},
					"channel_id":          map[string]any{"type": "string"},
					"requested_model":     map[string]any{"type": "string"},
					"upstream_model":      map[string]any{"type": "string"},
					"status":              map[string]any{"type": "string"},
					"settled":             map[string]any{"type": "boolean"},
					"cost_status":         map[string]any{"type": "string", "description": "Console cost verdict. estimated means the settled amount includes an estimate. unpriced_search_fee means the amount excludes a search fee, even when cost_pending is false."},
					"cost_estimated":      map[string]any{"type": "boolean", "description": "True when the settled amount includes an estimate."},
					"cost_pending":        map[string]any{"type": "boolean"},
					"input_tokens":        map[string]any{"type": "integer"},
					"output_tokens":       map[string]any{"type": "integer"},
					"cache_read_tokens":   map[string]any{"type": "integer"},
					"cache_write_tokens":  map[string]any{"type": "integer"},
					"microdollars":        map[string]any{"type": "integer"},
					"currency":            map[string]any{"type": "string"},
					"native_currency":     map[string]any{"type": "string"},
					"native_cost_micros":  map[string]any{"type": "integer"},
					"fx_rate_bps":         map[string]any{"type": "integer"},
					"settled_cost_micros": map[string]any{"type": "integer"},
					"org_share_bps":       map[string]any{"type": "integer"},
					"price_source":        map[string]any{"type": "string"},
					"latency_ms":          map[string]any{"type": "integer"},
					"created_at":          map[string]any{"type": "string", "format": "date-time"},
					"settled_at":          map[string]any{"type": "string", "format": "date-time"},
				},
				"required": []string{"id", "request_id", "principal", "principal_kind", "status", "settled", "cost_status", "cost_pending", "price_source", "created_at"},
			},
			"UsageSummary": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_count":      map[string]any{"type": "integer"},
					"estimated_requests": map[string]any{"type": "integer", "description": "Number of estimated requests included in the settled totals."},
					"settled_count":      map[string]any{"type": "integer"},
					"pending_count":      map[string]any{"type": "integer"},
					"cost_pending_count": map[string]any{"type": "integer"},
					"input_tokens":       map[string]any{"type": "integer"},
					"output_tokens":      map[string]any{"type": "integer"},
					"cache_read_tokens":  map[string]any{"type": "integer"},
					"cache_write_tokens": map[string]any{"type": "integer"},
					"totals_by_currency": map[string]any{"type": "object"},
					"by_principal":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"by_model":           map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"by_channel":         map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
				"required": []string{"request_count", "settled_count", "pending_count", "cost_pending_count", "input_tokens", "output_tokens", "totals_by_currency"},
			},
		},
	}
}

func (g *Gateway) handleMgmtV1OpenAPI(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, buildMgmtV1OpenAPI())
}
