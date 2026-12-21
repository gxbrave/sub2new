package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCompatibilityCORS(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "https://backend.example")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"invalid key"}}`)
			return
		}
		if r.URL.Path == "/v1/usage" {
			io.WriteString(w, `{"remaining":2}`)
			return
		}
		io.WriteString(w, `{"data":[{"id":"gemini-3.1-flash-image"}]}`)
	}))
	defer upstream.Close()
	handler := New(upstream.URL, time.Second, 1<<20)

	for _, tc := range []struct{ path, origin, want string }{
		{"/v1/models", "null", "gemini-3.1-flash-image"},
		{"/models/", "plugin://panel", "gemini-3.1-flash-image"},
		{"/api/user/groups", "https://client.example", "Others"},
		{"/api/usage/token", "null", `"total_available":1000000`},
		{"/api/status", "null", "sub2new"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			request := func(method, key string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, tc.path, nil)
				r.Header.Set("Origin", tc.origin)
				if method == http.MethodOptions {
					r.Header.Set("Access-Control-Request-Method", "GET")
					r.Header.Set("Access-Control-Request-Headers", "authorization, x-untrusted")
				}
				if key != "" {
					r.Header.Set("Authorization", "Bearer "+key)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if origins := w.Header().Values("Access-Control-Allow-Origin"); len(origins) != 1 || origins[0] != "*" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
					t.Fatalf("unexpected CORS policy: %v", w.Header())
				}
				return w
			}
			pre := request(http.MethodOptions, "")
			allowed := strings.ToLower(pre.Header().Get("Access-Control-Allow-Headers"))
			if pre.Code != 204 || pre.Body.Len() != 0 || !strings.Contains(pre.Header().Get("Access-Control-Allow-Methods"), "GET") || !strings.Contains(allowed, "authorization") || strings.Contains(allowed, "x-untrusted") {
				t.Fatalf("preflight: %d %v", pre.Code, pre.Header())
			}
			if w := request(http.MethodGet, "test-key"); w.Code != 200 || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("GET: %d %s", w.Code, w.Body)
			}
			if tc.path != "/api/status" {
				if w := request(http.MethodGet, ""); w.Code != 401 {
					t.Fatalf("unauthenticated GET: %d", w.Code)
				}
			}
		})
	}
}

func TestOtherOptionsKeepUpstreamPolicy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "https://backend.example")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, r.Method+" "+r.RequestURI)
	}))
	defer upstream.Close()
	handler := New(upstream.URL, time.Second, 1<<20)
	for _, tc := range []struct{ path, origin, method string }{
		{"/v1/models", "", "GET"},
		{"/v1/models", "null", ""},
		{"/v1/models", "null", "POST"},
		{"/v1/models?client_version=1", "null", "GET"},
		{"/models?format=codex", "null", "GET"},
		{"/api/v1/user/profile", "null", "GET"},
		{"/api/user/login", "null", "POST"},
		{"/v1beta/models/example:generateContent", "null", "POST"},
	} {
		r := httptest.NewRequest(http.MethodOptions, tc.path, nil)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Access-Control-Request-Method", tc.method)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "https://backend.example" || w.Body.String() != "OPTIONS "+tc.path {
			t.Errorf("%+v: %d %v %s", tc, w.Code, w.Header(), w.Body)
		}
	}
}
