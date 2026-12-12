package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDiscoveryUsesOnlyTheRequestKeyGroup(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.URL.RawQuery != "" {
			http.Error(w, "discovery must use GET /v1/models with no query", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer key-a":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-a","object":"model","owned_by":"openai","created":10}]}`))
		case "Bearer key-b":
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-b","type":"model","display_name":"Claude B","created_at":"2024-01-01T00:00:00Z"}]}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid API Key","type":"authentication_error"}}`))
		}
	}))
	defer upstream.Close()
	handler := New(upstream.URL, time.Second, 1<<20)

	tests := []struct {
		path string
		want string
	}{
		{"/api/user/groups", `{"Others":{"ratio":1,"desc":"Others"}}`},
		{"/api/user/self/groups/", `{"Others":{"ratio":1,"desc":"Others"}}`},
		{"/api/group/", `["Others"]`},
		{"/api/user/models", `["$MODEL"]`},
		{"/api/user/models?group=Others", `["$MODEL"]`},
		{"/api/user/models?group=unrelated", `[]`},
		{"/api/user/models?group=auto", `[]`},
		{"/api/user/models?group=Others&client_version=9&format=codex", `["$MODEL"]`},
		{"/api/models", `{"Others":["$MODEL"]}`},
		{"/api/channel/models_enabled", `["$MODEL"]`},
		{"/api/channel/tag/models?group=Others", `["$MODEL"]`},
		{"/api/models/", `{"items":[{"id":"$MODEL","model_name":"$MODEL","name":"$MODEL","vendor_id":1,"group":"Others","status":1}],"total":1,"page":1,"page_size":1}`},
		{"/api/models/search", `{"items":[{"id":"$MODEL","model_name":"$MODEL","name":"$MODEL","vendor_id":1,"group":"Others","status":1}],"total":1,"page":1,"page_size":1}`},
		{"/api/vendors/", `{"items":[{"id":1,"name":"Others","description":"Others","status":1}],"total":1,"page":1,"page_size":1}`},
		{"/api/vendors/1", `{"id":1,"name":"Others","description":"Others","status":1}`},
		{"/api/channel/", `{"items":[{"id":1,"name":"Others","group":"Others","type":1,"status":1,"models":"$MODEL"}],"total":1,"page":1,"page_size":1,"type_counts":{"1":1}}`},
		{"/api/channel/1", `{"id":1,"name":"Others","group":"Others","type":1,"status":1,"models":"$MODEL"}`},
	}
	for _, key := range []struct{ token, model string }{{"key-a", "gpt-a"}, {"key-b", "claude-b"}, {"key-a", "gpt-a"}} {
		for _, tc := range tests {
			t.Run(key.token+tc.path, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodGet, tc.path, nil)
				r.Header.Set("Authorization", "Bearer "+key.token)
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, r)
				if recorder.Code != http.StatusOK {
					t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
				}
				var result struct {
					Success bool `json:"success"`
					Data    any  `json:"data"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				var want any
				if err := json.Unmarshal([]byte(strings.ReplaceAll(tc.want, "$MODEL", key.model)), &want); err != nil {
					t.Fatal(err)
				}
				if !result.Success || !reflect.DeepEqual(result.Data, want) {
					t.Fatalf("result = %s, want data = %v", recorder.Body.String(), want)
				}
				if recorder.Header().Get("Cache-Control") != "private, no-store" {
					t.Fatal("discovery must not be shared across API Keys")
				}
			})
		}
		for _, path := range []string{"/v1/models", "/v1/models/", "/models", "/api/channel/models"} {
			t.Run(key.token+path, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.Header.Set("Authorization", "Bearer "+key.token)
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, r)
				var result struct {
					Success bool   `json:"success"`
					Object  string `json:"object"`
					Data    []struct {
						ID      string `json:"id"`
						Object  string `json:"object"`
						Owner   string `json:"owned_by"`
						Created int64  `json:"created"`
					} `json:"data"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if recorder.Code != http.StatusOK || !result.Success || result.Object != "list" || len(result.Data) != 1 {
					t.Fatalf("response = %s", recorder.Body.String())
				}
				model := result.Data[0]
				if model.ID != key.model || model.Owner != "Others" || model.Object != "model" || model.Created == 0 {
					t.Fatalf("model = %#v", model)
				}
			})
		}
	}
}

func TestDiscoveryPreservesUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		wantStatus int
	}{
		{"unauthorized", 401, `{"error":{"message":"invalid API Key"}}`, 401},
		{"unassigned", 403, `{"code":403,"message":"group required"}`, 403},
		{"rate limit", 429, `{"error":{"message":"too many requests"}}`, 429},
		{"application error", 200, `{"code":403,"message":"group denied","data":[]}`, 200},
		{"OpenAI error", 200, `{"error":{"message":"group denied"}}`, 200},
		{"compatibility error", 200, `{"success":false,"message":"group denied"}`, 200},
		{"not JSON", 200, `<!DOCTYPE html>`, 502},
		{"no models array", 200, `{"object":"list"}`, 502},
		{"invalid entry", 200, `{"data":[{"name":"model"}]}`, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer upstream.Close()
			handler := New(upstream.URL, time.Second, 1<<20)
			for _, path := range []string{"/api/user/groups", "/api/group/", "/api/user/models?group=Others", "/v1/models", "/api/vendors/"} {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
				var result map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if recorder.Code != tc.wantStatus || result["success"] != false || result["data"] != nil {
					t.Fatalf("%s: status = %d, response = %s", path, recorder.Code, recorder.Body.String())
				}
			}
		})
	}
}

func TestDiscoverySupportsKeyHeadersAndEmptyModelLists(t *testing.T) {
	for _, tc := range []struct{ header, value, path string }{
		{"X-Api-Key", "key-a", "/v1/models"},
		{"X-Goog-Api-Key", "key-a", "/api/user/models?group=Others"},
		{"X-Goog-Api-Key", "key-a", "/api/user/models?group=Others&key=key-a"},
	} {
		t.Run(tc.header+tc.path, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(tc.header) != tc.value || r.URL.RawQuery != "" {
					http.Error(w, "wrong credentials", http.StatusUnauthorized)
					return
				}
				_, _ = fmt.Fprint(w, `{"object":"list","data":[]}`)
			}))
			defer upstream.Close()
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if !strings.Contains(tc.path, "&key=") {
				r.Header.Set(tc.header, tc.value)
			}
			recorder := httptest.NewRecorder()
			New(upstream.URL, time.Second, 1<<20).ServeHTTP(recorder, r)
			if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"data":[]`) {
				t.Fatalf("response = %s", recorder.Body.String())
			}
		})
	}
}
