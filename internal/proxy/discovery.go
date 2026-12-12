package proxy

import (
	"fmt"
	"net/http"
	"strings"
)

// Others is a display alias for the group bound to the request's API Key.
// It never selects or changes a group on the upstream server.
const exposedGroup = "Others"

type discoveryView uint8

const (
	discoveryGroups discoveryView = iota
	discoveryGroupNames
	discoveryModelIDs
	discoveryDashboard
	discoveryModels
	discoveryCatalog
	discoveryVendors
	discoveryChannels
	discoveryVendor
	discoveryChannel
)

func resolveDiscovery(path string) (discoveryView, bool) {
	switch strings.TrimSuffix(path, "/") {
	case "/api/user/groups", "/api/user/self/groups":
		return discoveryGroups, true
	case "/api/group":
		return discoveryGroupNames, true
	case "/api/user/models", "/api/channel/models_enabled", "/api/channel/tag/models":
		return discoveryModelIDs, true
	case "/api/models":
		// New API distinguishes the dashboard catalog from the metadata list
		// using a trailing slash.
		if strings.HasSuffix(path, "/") {
			return discoveryCatalog, true
		}
		return discoveryDashboard, true
	case "/api/models/search", "/api/models/missing", "/api/models/square_usage":
		return discoveryCatalog, true
	case "/v1/models", "/models", "/api/channel/models":
		return discoveryModels, true
	case "/api/vendors", "/api/vendors/search":
		return discoveryVendors, true
	case "/api/vendors/1":
		return discoveryVendor, true
	case "/api/channel":
		return discoveryChannels, true
	case "/api/channel/1":
		return discoveryChannel, true
	default:
		return 0, false
	}
}

func (h *Handler) serveDiscovery(w http.ResponseWriter, r *http.Request, view discoveryView) {
	value, ok := h.requestKeyJSON(w, r, "/v1/models")
	if !ok {
		return
	}
	models, err := keyModels(value)
	if err != nil {
		writeKeyError(w, http.StatusBadGateway, "invalid model list from Sub2API")
		return
	}

	if group := r.URL.Query().Get("group"); group != "" && group != exposedGroup {
		models = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, discoveryResponse(view, models))
}

// requestKeyJSON queries a canonical API Key endpoint without forwarding
// client-specific management or format parameters. The same key is used for
// model discovery and usage; neither path can access an administrator identity.
func (h *Handler) requestKeyJSON(w http.ResponseWriter, r *http.Request, path string) (map[string]any, bool) {
	upstreamRequest := r.Clone(r.Context())
	upstreamRequest.URL.RawQuery = ""
	upstreamRequest.Header.Del("If-None-Match")
	upstreamRequest.Header.Del("If-Modified-Since")
	upstreamRequest.Header.Del("Accept-Encoding")
	upstreamRequest.Header.Set("Accept", "application/json")
	// Sub2API also accepts Gemini keys in this query parameter. Move it to
	// a header so the canonical discovery URL contains no credentials.
	if key := r.URL.Query().Get("key"); key != "" && upstreamRequest.Header.Get("Authorization") == "" && upstreamRequest.Header.Get("X-Api-Key") == "" && upstreamRequest.Header.Get("X-Goog-Api-Key") == "" {
		upstreamRequest.Header.Set("X-Goog-Api-Key", key)
	}

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Vary", "Authorization, X-Api-Key, X-Goog-Api-Key")
	body, status, headers, err := h.doRequest(r.Context(), upstreamRequest, path, nil)
	if err != nil {
		writeKeyError(w, http.StatusBadGateway, "Sub2API is unavailable")
		return nil, false
	}
	if retryAfter := headers.Get("Retry-After"); retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	value, err := decodeObject(body)
	if err != nil || value == nil {
		writeKeyError(w, http.StatusBadGateway, "invalid response from Sub2API")
		return nil, false
	}
	success, _ := value["success"].(bool)
	_, hasSuccess := value["success"]
	if status >= 400 || isErrorEnvelope(value) || value["error"] != nil || (hasSuccess && !success) {
		message := stringValue(value["message"])
		if upstreamError, ok := value["error"].(map[string]any); ok && message == "" {
			message = stringValue(upstreamError["message"])
		}
		value["success"] = false
		value["message"] = message
		value["code"] = false
		delete(value, "data")
		writeJSON(w, status, value)
		return nil, false
	}
	if status != http.StatusOK {
		writeKeyError(w, http.StatusBadGateway, "unexpected response from Sub2API")
		return nil, false
	}
	return value, true
}

func writeKeyError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"success": false, "code": false, "message": message})
}

func keyModels(value map[string]any) ([]map[string]any, error) {
	entries, ok := value["data"].([]any)
	if !ok {
		return nil, fmt.Errorf("missing model data array")
	}
	models := make([]map[string]any, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		model, ok := entry.(map[string]any)
		if !ok || stringValue(model["id"]) == "" {
			return nil, fmt.Errorf("invalid model entry")
		}
		id := stringValue(model["id"])
		if seen[id] {
			continue
		}
		seen[id] = true
		out := cloneMap(model)
		out["object"] = "model"
		out["owned_by"] = exposedGroup
		if _, exists := out["created"]; !exists {
			out["created"] = timeValue(model["created_at"])
		}
		models = append(models, out)
	}
	return models, nil
}

func discoveryResponse(view discoveryView, models []map[string]any) map[string]any {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, stringValue(model["id"]))
	}
	vendor := map[string]any{"id": 1, "name": exposedGroup, "description": exposedGroup, "status": 1}
	channel := map[string]any{
		"id": 1, "name": exposedGroup, "group": exposedGroup,
		"type": 1, "status": 1, "models": strings.Join(ids, ","),
	}
	response := map[string]any{"success": true, "message": ""}
	switch view {
	case discoveryGroups:
		response["data"] = map[string]any{exposedGroup: map[string]any{"ratio": 1, "desc": exposedGroup}}
	case discoveryGroupNames:
		response["data"] = []string{exposedGroup}
	case discoveryModelIDs:
		response["data"] = ids
	case discoveryDashboard:
		response["data"] = map[string]any{exposedGroup: ids}
	case discoveryModels:
		response["data"] = models
		response["object"] = "list"
	case discoveryCatalog:
		items := make([]map[string]any, 0, len(ids))
		for _, id := range ids {
			items = append(items, map[string]any{
				"id": id, "model_name": id, "name": id,
				"vendor_id": 1, "group": exposedGroup, "status": 1,
			})
		}
		response["data"] = discoveryPage(items)
	case discoveryVendors:
		response["data"] = discoveryPage([]map[string]any{vendor})
	case discoveryChannels:
		page := discoveryPage([]map[string]any{channel})
		page["type_counts"] = map[string]int{"1": 1}
		response["data"] = page
	case discoveryVendor:
		response["data"] = vendor
	case discoveryChannel:
		response["data"] = channel
	}
	return response
}

func discoveryPage(items []map[string]any) map[string]any {
	return map[string]any{"items": items, "total": len(items), "page": 1, "page_size": max(1, len(items))}
}
