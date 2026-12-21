package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Only inspect the model segment. An image-related query parameter, prompt,
// or upstream prefix must not change sampling for an unrelated model.
func isGeminiImageRequest(r *http.Request) bool {
	if r.Method != http.MethodPost || r.Header.Get("Upgrade") != "" {
		return false
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	prefix, target, ok := strings.Cut(path, "/models/")
	if !ok || (prefix != "/v1beta" && prefix != "/v1" && prefix != "/antigravity/v1beta") {
		return false
	}
	model, action, ok := strings.Cut(target, ":")
	if !ok || strings.Contains(model, "/") || (action != "generateContent" && action != "streamGenerateContent") {
		return false
	}
	model = strings.ToLower(model)
	return strings.Contains(model, "image") || strings.Contains(model, "banana")
}

// Forward through the normal reverse proxy so SSE, cancellation, headers and
// query strings keep their original behavior. Never retry a paid generation.
func (h *Handler) serveGeminiImage(w http.ResponseWriter, r *http.Request) {
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		h.reverseProxy.ServeHTTP(w, r)
		return
	}
	body, err := h.readBody(r)
	if err != nil {
		writeKeyError(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	if updated, changed := removeImageSamplingParams(body); changed {
		body = updated
		r.Header.Del("Content-Length")
		r.Header.Del("Content-MD5")
		r.Header.Del("Content-Digest")
		r.Header.Del("Digest")
		r.TransferEncoding = nil
		r.ContentLength = int64(len(body))
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.GetBody = nil
	h.reverseProxy.ServeHTTP(w, r)
}

// Keep numbers and opaque image data as raw JSON. Leave the original bytes
// untouched when there is no matching field or the upstream must validate it.
func removeImageSamplingParams(body []byte) ([]byte, bool) {
	var payload map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil {
		return body, false
	}
	changed := false
	for _, name := range []string{"generationConfig", "generation_config"} {
		var config map[string]json.RawMessage
		if raw, ok := payload[name]; !ok || json.Unmarshal(raw, &config) != nil {
			continue
		}
		before := len(config)
		delete(config, "temperature")
		delete(config, "topP")
		delete(config, "top_p")
		delete(config, "topp")
		if len(config) == before {
			continue
		}
		encoded, err := json.Marshal(config)
		if err != nil {
			return body, false
		}
		payload[name] = encoded
		changed = true
	}
	if !changed {
		return body, false
	}
	updated, err := json.Marshal(payload)
	if err != nil {
		return body, false
	}
	return updated, true
}
