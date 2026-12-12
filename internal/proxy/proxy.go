package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	quotaPerDollar = 500000.0
	healthPath     = "/health"
)

// Handler exposes the New API shaped surface and uses the caller's own
// credentials when talking to Sub2API. It deliberately has no shared backend
// token: login creates a Sub2API session for that caller, and later requests
// carry that session's Bearer token.
type Handler struct {
	upstream     *url.URL
	client       *http.Client
	maxBodyBytes int64
}

func New(upstream string, timeout time.Duration, maxBodyBytes int64) http.Handler {
	u, err := url.Parse(strings.TrimRight(upstream, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		panic(fmt.Sprintf("invalid SUB2API_URL %q", upstream))
	}
	return &Handler{
		upstream:     u,
		client:       &http.Client{Timeout: timeout},
		maxBodyBytes: maxBodyBytes,
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path == healthPath {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
		return
	}

	route := resolveRoute(r.Method, r.URL.Path)
	if route.kind == routeUnsupported {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"success": false,
			"message": "sub2new does not support this management endpoint yet",
		})
		return
	}

	if route.kind == routeRaw {
		h.forwardRaw(w, r, r.URL.Path)
		return
	}

	body, err := h.readBody(r)
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"success": false, "message": err.Error()})
		return
	}
	if route.requestTransform != nil {
		body, err = route.requestTransform(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
	}

	responseBody, status, headers, err := h.doRequest(r.Context(), r, route.targetPath, body)
	if err != nil {
		log.Printf("upstream request %s %s: %v", r.Method, route.targetPath, err)
		writeJSON(w, http.StatusBadGateway, map[string]any{"success": false, "message": "Sub2API is unavailable"})
		return
	}
	copyResponseHeaders(w.Header(), headers)
	if route.responseTransform != nil {
		responseBody, err = route.responseTransform(responseBody)
	} else if route.responseTransformWithRequest != nil {
		responseBody, err = route.responseTransformWithRequest(responseBody, r)
	}
	if route.responseTransform != nil || route.responseTransformWithRequest != nil {
		if err != nil {
			status = http.StatusBadGateway
			responseBody, _ = json.Marshal(map[string]any{"success": false, "message": "invalid response from Sub2API"})
		}
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(responseBody)
}

type routeKind uint8

const (
	routeUnsupported routeKind = iota
	routeRaw
	routeMapped
)

type route struct {
	kind                         routeKind
	targetPath                   string
	requestTransform             func([]byte) ([]byte, error)
	responseTransform            func([]byte) ([]byte, error)
	responseTransformWithRequest func([]byte, *http.Request) ([]byte, error)
}

func resolveRoute(method, path string) route {
	trimmed := strings.TrimSuffix(path, "/")
	if strings.HasPrefix(path, "/v1/") || path == "/v1" || strings.HasPrefix(path, "/v1beta/") || strings.HasPrefix(path, "/backend-api/") {
		return route{kind: routeRaw}
	}

	switch trimmed {
	case "/api/user/login":
		return route{kind: routeMapped, targetPath: "/api/v1/auth/login", requestTransform: transformLoginRequest, responseTransform: transformLoginResponse}
	case "/api/user/login/2fa":
		return route{kind: routeMapped, targetPath: "/api/v1/auth/login/2fa", requestTransform: transformTwoFactorRequest, responseTransform: transformAuthResponse}
	case "/api/user/auth/refresh":
		return route{kind: routeMapped, targetPath: "/api/v1/auth/refresh", responseTransform: compatResponse}
	case "/api/user/auth/logout":
		return route{kind: routeMapped, targetPath: "/api/v1/auth/logout", responseTransform: compatResponse}
	case "/api/user/self":
		return route{kind: routeMapped, targetPath: "/api/v1/auth/me", responseTransform: transformProfileResponse}
	case "/api/user/self/groups", "/api/user/groups":
		return route{kind: routeMapped, targetPath: "/api/v1/groups/available", responseTransform: transformGroupsResponse}
	case "/api/user/models":
		return route{kind: routeMapped, targetPath: "/api/v1/model-plaza", responseTransformWithRequest: transformUserModelsResponseForRequest}
	case "/api/models":
		return route{kind: routeMapped, targetPath: "/api/v1/model-plaza", responseTransform: transformDashboardModelsResponse}
	case "/api/models/search", "/api/models/missing", "/api/models/square_usage":
		return route{kind: routeMapped, targetPath: "/api/v1/model-plaza", responseTransform: transformModelCatalogResponse}
	case "/api/channel/models", "/api/channel/models_enabled", "/api/channel/tag/models":
		return route{kind: routeMapped, targetPath: "/api/v1/channels/available", responseTransform: transformOpenAIModelsResponse}
	case "/api/vendors", "/api/vendors/search":
		return route{kind: routeMapped, targetPath: "/api/v1/model-plaza", responseTransform: transformVendorResponse}
	case "/api/group":
		return route{kind: routeMapped, targetPath: "/api/v1/admin/groups", responseTransform: transformGroupAdminResponse}
	case "/api/channel":
		return route{kind: routeMapped, targetPath: "/api/v1/admin/channels", responseTransform: compatResponse}
	case "/api/token":
		return route{kind: routeMapped, targetPath: "/api/v1/keys", responseTransform: compatResponse}
	}

	if strings.HasPrefix(trimmed, "/api/channel/") {
		suffix := strings.TrimPrefix(trimmed, "/api/channel")
		if strings.HasPrefix(suffix, "/update_balance") {
			return route{kind: routeMapped, targetPath: "/api/v1/admin/channels", responseTransform: transformNoopBalanceResponse}
		}
		if suffix == "/models" || suffix == "/models_enabled" || suffix == "/tag/models" {
			return route{kind: routeMapped, targetPath: "/api/v1/channels/available", responseTransform: transformOpenAIModelsResponse}
		}
		return route{kind: routeMapped, targetPath: "/api/v1/admin/channels" + suffix, responseTransform: compatResponse}
	}
	if strings.HasPrefix(trimmed, "/api/group/") {
		suffix := strings.TrimPrefix(trimmed, "/api/group")
		return route{kind: routeMapped, targetPath: "/api/v1/admin/groups" + suffix, responseTransform: transformGroupAdminResponse}
	}
	if strings.HasPrefix(trimmed, "/api/token/") {
		suffix := strings.TrimPrefix(trimmed, "/api/token")
		return route{kind: routeMapped, targetPath: "/api/v1/keys" + suffix, responseTransform: compatResponse}
	}

	// The gateway API is intentionally handled as a transparent stream. This
	// keeps SSE, file uploads, and future OpenAI-compatible endpoints intact.
	if method == http.MethodGet && (path == "/" || path == "/api/status") {
		return route{kind: routeMapped, targetPath: "/health", responseTransform: compatResponse}
	}
	return route{kind: routeUnsupported}
}

func (h *Handler) forwardRaw(w http.ResponseWriter, r *http.Request, path string) {
	target := h.targetURL(path, r.URL.RawQuery)
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"success": false, "message": "invalid upstream URL"})
		return
	}
	copyRequestHeaders(req.Header, r.Header, r)
	resp, err := h.client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"success": false, "message": "Sub2API is unavailable"})
		return
	}
	defer resp.Body.Close()
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (h *Handler) doRequest(ctx context.Context, original *http.Request, path string, body []byte) ([]byte, int, http.Header, error) {
	target := h.targetURL(path, original.URL.RawQuery)
	req, err := http.NewRequestWithContext(ctx, original.Method, target, bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, err
	}
	copyRequestHeaders(req.Header, original.Header, original)
	if body == nil {
		req.Body = http.NoBody
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, h.maxBodyBytes+1))
	if err != nil {
		return nil, 0, nil, err
	}
	if int64(len(responseBody)) > h.maxBodyBytes {
		return nil, 0, nil, errors.New("upstream response is too large")
	}
	return responseBody, resp.StatusCode, resp.Header, nil
}

func (h *Handler) readBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, h.maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > h.maxBodyBytes {
		return nil, fmt.Errorf("request body exceeds %d bytes", h.maxBodyBytes)
	}
	return body, nil
}

func (h *Handler) targetURL(path, rawQuery string) string {
	u := *h.upstream
	u.Path = strings.TrimRight(h.upstream.Path, "/") + path
	u.RawQuery = rawQuery
	return u.String()
}

func copyRequestHeaders(dst, src http.Header, r *http.Request) {
	for key, values := range src {
		if isHopByHopHeader(key) || strings.EqualFold(key, "Host") {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
	if forwarded := strings.TrimSpace(src.Get("X-Forwarded-For")); forwarded != "" {
		dst.Set("X-Forwarded-For", forwarded+", "+r.RemoteAddr)
	} else if r.RemoteAddr != "" {
		dst.Set("X-Forwarded-For", r.RemoteAddr)
	}
	if dst.Get("X-Forwarded-Proto") == "" {
		dst.Set("X-Forwarded-Proto", requestScheme(r))
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for key, values := range src {
		if isHopByHopHeader(key) || strings.EqualFold(key, "Content-Length") {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func isHopByHopHeader(key string) bool {
	switch strings.ToLower(key) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func decodeObject(body []byte) (map[string]any, error) {
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return value, nil
}

func compatResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	if _, hasCode := value["code"]; !hasCode {
		return body, nil
	}
	out := map[string]any{
		"success": numberIsZero(value["code"]),
		"message": stringValue(value["message"]),
	}
	if data, ok := value["data"]; ok {
		out["data"] = data
	}
	return json.Marshal(out)
}

func transformLoginRequest(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return nil, err
	}
	if _, ok := value["email"]; !ok {
		value["email"] = value["username"]
	}
	delete(value, "username")
	return json.Marshal(value)
}

func transformTwoFactorRequest(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return nil, err
	}
	if _, ok := value["temp_token"]; !ok {
		if token, exists := value["flow_token"]; exists {
			value["temp_token"] = token
		} else if token, exists := value["token"]; exists {
			value["temp_token"] = token
		}
	}
	if _, ok := value["totp_code"]; !ok {
		if code, exists := value["code"]; exists {
			value["totp_code"] = code
		}
	}
	delete(value, "flow_token")
	delete(value, "token")
	delete(value, "code")
	return json.Marshal(value)
}

func transformLoginResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	data, _ := value["data"].(map[string]any)
	if data == nil {
		return compatResponse(body)
	}
	if requires2FA, ok := data["requires_2fa"].(bool); ok && requires2FA {
		outData := map[string]any{
			"flow_token":        data["temp_token"],
			"requires_2fa":      true,
			"user_email_masked": data["user_email_masked"],
		}
		return json.Marshal(map[string]any{"success": true, "message": "", "data": outData})
	}
	return transformAuthData(data)
}

func transformAuthResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	data, _ := value["data"].(map[string]any)
	if data == nil {
		return compatResponse(body)
	}
	return transformAuthData(data)
}

func transformAuthData(data map[string]any) ([]byte, error) {
	user, _ := data["user"].(map[string]any)
	if user != nil {
		data["user"] = transformUser(user)
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": data})
}

func transformProfileResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	data, _ := value["data"].(map[string]any)
	if data != nil {
		value["data"] = transformUser(data)
	}
	return compatResponseForMap(value)
}

func transformUser(user map[string]any) map[string]any {
	out := cloneMap(user)
	if email := stringValue(user["email"]); stringValue(out["username"]) == "" {
		out["username"] = email
	}
	if role := stringValue(user["role"]); role != "" {
		switch strings.ToLower(role) {
		case "admin":
			out["role"] = 10
		default:
			out["role"] = 1
		}
	}
	if status := stringValue(user["status"]); status != "" {
		if strings.EqualFold(status, "active") || strings.EqualFold(status, "enabled") {
			out["status"] = 1
		} else {
			out["status"] = 2
		}
	}
	if balance, ok := numberValue(user["balance"]); ok {
		out["quota"] = math.Round(balance * quotaPerDollar)
		if _, exists := out["used_quota"]; !exists {
			out["used_quota"] = 0
		}
	}
	if created := timeValue(user["created_at"]); created != 0 {
		out["created_at"] = created
	}
	delete(out, "balance")
	delete(out, "frozen_balance")
	delete(out, "allowed_groups")
	return out
}

func transformGroupsResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	if isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	groups, _ := value["data"].([]any)
	out := map[string]any{}
	for _, item := range groups {
		group, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := stringValue(group["name"])
		if name == "" {
			continue
		}
		ratio := group["rate_multiplier"]
		if ratio == nil {
			ratio = 1
		}
		out[name] = map[string]any{"ratio": ratio, "desc": stringValue(group["description"])}
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": out})
}

func transformUserModelsResponse(body []byte) ([]byte, error) {
	if value, err := decodeObject(body); err == nil && isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	modelsByPlatform := extractModels(body)
	models := uniqueModels(modelsByPlatform)
	return json.Marshal(map[string]any{"success": true, "message": "", "data": models})
}

func transformUserModelsResponseForRequest(body []byte, request *http.Request) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	if isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	groupName := strings.TrimSpace(request.URL.Query().Get("group"))
	if groupName == "" || groupName == "auto" {
		return transformUserModelsResponse(body)
	}

	data, _ := value["data"].(map[string]any)
	filtered := map[string][]string{}
	if data != nil {
		groups, _ := data["groups"].([]any)
		for _, raw := range groups {
			group, ok := raw.(map[string]any)
			if !ok || stringValue(group["name"]) != groupName {
				continue
			}
			platform := stringValue(group["platform"])
			for _, model := range plazaModels(group["models"]) {
				filtered[platform] = appendUnique(filtered[platform], model)
			}
		}
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": uniqueModels(filtered)})
}

func transformDashboardModelsResponse(body []byte) ([]byte, error) {
	if value, err := decodeObject(body); err == nil && isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	modelsByPlatform := extractModels(body)
	out := map[string]any{}
	for platform, models := range modelsByPlatform {
		out[platform] = models
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": out})
}

func transformOpenAIModelsResponse(body []byte) ([]byte, error) {
	if value, err := decodeObject(body); err == nil && isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	models := uniqueModels(extractModels(body))
	data := make([]map[string]any, 0, len(models))
	for _, model := range models {
		data = append(data, map[string]any{"id": model, "object": "model", "created": 0, "owned_by": "sub2api"})
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": data, "object": "list"})
}

func transformModelCatalogResponse(body []byte) ([]byte, error) {
	if value, err := decodeObject(body); err == nil && isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	models := uniqueModels(extractModels(body))
	items := make([]map[string]any, 0, len(models))
	for _, model := range models {
		items = append(items, map[string]any{"id": model, "model_name": model, "name": model, "status": 1})
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": map[string]any{"items": items, "total": len(items), "page": 1, "page_size": len(items)}})
}

func transformVendorResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	if isErrorEnvelope(value) {
		return compatResponseForMap(value)
	}
	channels, _ := value["data"].([]any)
	items := make([]map[string]any, 0, len(channels))
	for _, item := range channels {
		channel, ok := item.(map[string]any)
		if !ok {
			continue
		}
		items = append(items, map[string]any{
			"id":          channel["name"],
			"name":        channel["name"],
			"description": channel["description"],
		})
	}
	if data, ok := value["data"].(map[string]any); ok {
		if groups, ok := data["groups"].([]any); ok {
			items = items[:0]
			for _, raw := range groups {
				group, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				items = append(items, map[string]any{
					"id":          group["id"],
					"name":        group["name"],
					"description": group["description"],
					"platform":    group["platform"],
				})
			}
		}
	}
	return json.Marshal(map[string]any{"success": true, "message": "", "data": map[string]any{"items": items, "total": len(items), "page": 1, "page_size": len(items)}})
}

func transformGroupAdminResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	if data, ok := value["data"].(map[string]any); ok {
		if items, ok := data["items"].([]any); ok {
			for _, item := range items {
				if group, ok := item.(map[string]any); ok {
					group["ratio"] = group["rate_multiplier"]
				}
			}
		}
	}
	return compatResponseForMap(value)
}

func transformNoopBalanceResponse(body []byte) ([]byte, error) {
	value, err := decodeObject(body)
	if err != nil {
		return body, nil
	}
	return json.Marshal(map[string]any{
		"success": true,
		"message": "Sub2API manages provider balances internally; no channel balance update is required",
		"data":    value["data"],
	})
}

func compatResponseForMap(value map[string]any) ([]byte, error) {
	if _, ok := value["code"]; !ok {
		return json.Marshal(value)
	}
	out := map[string]any{
		"success": numberIsZero(value["code"]),
		"message": stringValue(value["message"]),
	}
	if data, ok := value["data"]; ok {
		out["data"] = data
	}
	return json.Marshal(out)
}

func extractModels(body []byte) map[string][]string {
	value, err := decodeObject(body)
	if err != nil {
		return nil
	}
	data := value["data"]
	out := map[string][]string{}
	if dataObject, ok := data.(map[string]any); ok {
		if groups, ok := dataObject["groups"].([]any); ok {
			for _, raw := range groups {
				group, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				platform := stringValue(group["platform"])
				for _, model := range plazaModels(group["models"]) {
					out[platform] = appendUnique(out[platform], model)
				}
			}
		}
	}
	channels, _ := data.([]any)
	for _, item := range channels {
		channel, ok := item.(map[string]any)
		if !ok {
			continue
		}
		platforms, _ := channel["platforms"].([]any)
		for _, raw := range platforms {
			platform, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name := stringValue(platform["platform"])
			for _, model := range platformModels(platform["supported_models"]) {
				out[name] = appendUnique(out[name], model)
			}
		}
	}
	return out
}

func plazaModels(value any) []string {
	entries, _ := value.([]any)
	models := make([]string, 0, len(entries))
	for _, raw := range entries {
		if model, ok := raw.(map[string]any); ok {
			if name := stringValue(model["name"]); name != "" {
				models = append(models, name)
			}
		}
	}
	return models
}

func platformModels(value any) []string {
	entries, _ := value.([]any)
	models := make([]string, 0, len(entries))
	for _, raw := range entries {
		if model, ok := raw.(map[string]any); ok {
			if name := stringValue(model["name"]); name != "" {
				models = append(models, name)
			}
		} else if name := stringValue(raw); name != "" {
			models = append(models, name)
		}
	}
	return models
}

func uniqueModels(byPlatform map[string][]string) []string {
	out := []string{}
	for _, models := range byPlatform {
		for _, model := range models {
			out = appendUnique(out, model)
		}
	}
	return out
}

func appendUnique(items []string, item string) []string {
	for _, existing := range items {
		if existing == item {
			return items
		}
	}
	return append(items, item)
}

func cloneMap(value map[string]any) map[string]any {
	out := make(map[string]any, len(value))
	for key, item := range value {
		out[key] = item
	}
	return out
}

func stringValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func numberIsZero(value any) bool {
	n, ok := numberValue(value)
	return ok && n == 0
}

func isErrorEnvelope(value map[string]any) bool {
	code, ok := value["code"]
	return ok && !numberIsZero(code)
}

func timeValue(value any) int64 {
	switch v := value.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t.Unix()
		}
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

var _ http.Handler = (*Handler)(nil)
