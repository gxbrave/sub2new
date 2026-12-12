package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLoginIsPerUserAndReturnsNewAPIShape(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/login" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		if request["email"] != "alice@example.com" || request["username"] != nil {
			t.Fatalf("login request = %#v", request)
		}
		_, _ = w.Write([]byte(`{"code":0,"message":"success","data":{"access_token":"backend-token","refresh_token":"refresh","expires_in":3600,"token_type":"Bearer","user":{"id":7,"email":"alice@example.com","role":"user","status":"active","balance":2.5}}}`))
	}))
	defer upstream.Close()

	server := httptest.NewServer(New(upstream.URL, time.Second, 1<<20))
	defer server.Close()
	response, err := http.Post(server.URL+"/api/user/login", "application/json", strings.NewReader(`{"username":"alice@example.com","password":"secret"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.StatusCode, body)
	}
	var result map[string]any
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	if result["success"] != true {
		t.Fatalf("result = %#v", result)
	}
	data := result["data"].(map[string]any)
	if data["access_token"] != "backend-token" {
		t.Fatalf("data = %#v", data)
	}
	user := data["user"].(map[string]any)
	if user["quota"] != 1.25e+06 || user["role"] != 1.0 {
		t.Fatalf("user = %#v", user)
	}
}

func TestBearerTokenIsForwardedToRawGateway(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer caller-token" {
			t.Fatalf("authorization = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()
	server := httptest.NewServer(New(upstream.URL, time.Second, 1<<20))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-test"}`))
	req.Header.Set("Authorization", "Bearer caller-token")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestGroupsAreConvertedToNewAPIMap(t *testing.T) {
	body := []byte(`{"code":0,"message":"success","data":[{"id":1,"name":"claude","description":"Claude group","rate_multiplier":1.2}]}`)
	result, err := transformGroupsResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(result), `"claude"`) || !strings.Contains(string(result), `"ratio":1.2`) {
		t.Fatalf("result = %s", result)
	}
}

func TestUserModelsCanBeFilteredByGroup(t *testing.T) {
	body := []byte(`{"code":0,"message":"success","data":{"groups":[{"name":"openai","platform":"openai","models":[{"name":"gpt-a"},{"name":"gpt-b"}]},{"name":"claude","platform":"anthropic","models":[{"name":"claude-a"}]}]}}`)
	request := httptest.NewRequest(http.MethodGet, "/api/user/models?group=claude", nil)
	result, err := transformUserModelsResponseForRequest(body, request)
	if err != nil {
		t.Fatal(err)
	}
	if string(result) != `{"data":["claude-a"],"message":"","success":true}` {
		t.Fatalf("result = %s", result)
	}
}
