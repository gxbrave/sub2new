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

func TestGeminiImageModelMatching(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/v1beta/models/gemini-3.1-flash-image:generateContent", true},
		{"/v1beta/models/vendor-NanoBanana-4:streamGenerateContent?alt=sse", true},
		{"/v1/models/FutureIMAGEalpha:generateContent", true},
		{"/antigravity/v1beta/models/banana:generateContent", true},
		{"/v1beta/models/%62AnAnA:generateContent", true},
		{"/v1beta/models/gemini-flash:generateContent?label=banana-image", false},
		{"/v1beta/models/banana:batchGenerateContent", false},
		{"/v1beta/models/image:countTokens", false},
		{"/v1beta/models/foo/image:generateContent", false},
		{"/custom/models/banana:generateContent", false},
		{"/v1/images/edits", false},
		{"/v1/chat/completions", false},
	} {
		r := httptest.NewRequest("POST", tc.path, nil)
		if got := isGeminiImageRequest(r); got != tc.want {
			t.Errorf("%s matched = %v, want %v", tc.path, got, tc.want)
		}
		r.Method = "GET"
		if isGeminiImageRequest(r) {
			t.Errorf("matched GET %s", tc.path)
		}
	}
}

func TestGeminiImageSamplingParams(t *testing.T) {
	const original = `{"contents":[{"parts":[{"text":"temperature: 0.8"},{"inlineData":{"mimeType":"image/png","data":"AA+/="}}]}],"generationConfig":{"temperature":0.8,"topP":0.95,"imageConfig":{"imageSize":"2K"},"maxOutputTokens":8192,"responseModalities":["IMAGE","TEXT"]},"temperature":1,"extra":{"temperature":0.2,"topP":0.8,"top_p":0.1,"id":9007199254740993}}`
	const unchanged = ` { "generationConfig" : {"topK": 30} } `
	for _, tc := range []struct {
		path, body, want, encoding string
	}{
		{"/v1beta/models/next-IMAGE:generateContent?x=a%2Fb&x=1", original, strings.Replace(original, `"temperature":0.8,"topP":0.95,`, "", 1), ""},
		{"/v1beta/models/BanaNa-v9:streamGenerateContent?alt=sse", `{"generation_config":{"temperature":0,"top_p":1}}`, `{"generation_config":{}}`, ""},
		{"/v1beta/models/banana:generateContent", `{"generationConfig":{"topP":0.95,"topK":40}}`, `{"generationConfig":{"topK":40}}`, ""},
		{"/v1beta/models/image:streamGenerateContent", `{"generationConfig":{"top_p":0},"generation_config":{"topP":null}}`, `{"generationConfig":{},"generation_config":{}}`, ""},
		{"/v1beta/models/image:generateContent", `{"generationConfig":{"temperature":1,"topP":1,"top_p":1,"topp":1,"seed":12}}`, `{"generationConfig":{"seed":12}}`, ""},
		{"/v1beta/models/banana:generateContent", `{"generationConfig":{"temperature":null}}`, `{"generationConfig":{}}`, ""},
		{"/v1beta/models/banana:generateContent", unchanged, unchanged, ""},
		{"/v1beta/models/banana:generateContent", "{invalid", "{invalid", ""},
		{"/v1beta/models/banana:generateContent", "opaque", "opaque", "gzip"},
		{"/v1beta/models/gemini-flash:generateContent", original, original, ""},
		{"/v1/chat/completions", original, original, ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, err := io.ReadAll(r.Body)
				if err != nil || r.RequestURI != tc.path || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Content-Encoding") != tc.encoding || r.ContentLength != int64(len(got)) {
					t.Errorf("forwarded request %s: length %d/%d, headers %v, err %v", r.RequestURI, r.ContentLength, len(got), r.Header, err)
				}
				if tc.body == tc.want {
					if string(got) != tc.want {
						t.Errorf("passthrough body changed: %s", got)
					}
				} else {
					canonical := func(data []byte) string {
						var v any
						d := json.NewDecoder(strings.NewReader(string(data)))
						d.UseNumber()
						if err := d.Decode(&v); err != nil {
							t.Error(err)
						}
						b, _ := json.Marshal(v)
						return string(b)
					}
					if canonical(got) != canonical([]byte(tc.want)) {
						t.Errorf("got %s, want %s", got, tc.want)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: ok\n\n")
			}))
			defer upstream.Close()
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
			r.Header.Set("Authorization", "Bearer test")
			if tc.encoding != "" {
				r.Header.Set("Content-Encoding", tc.encoding)
			}
			w := httptest.NewRecorder()
			New(upstream.URL, time.Second, 1<<20).ServeHTTP(w, r)
			if w.Code != 200 || w.Body.String() != "data: ok\n\n" {
				t.Fatalf("response: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestGeminiImageRequestLimit(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("oversized body was forwarded")
	}))
	defer upstream.Close()
	r := httptest.NewRequest("POST", "/v1beta/models/banana:generateContent", strings.NewReader(`{"generationConfig":{"temperature":0.8}}`))
	w := httptest.NewRecorder()
	New(upstream.URL, time.Second, 8).ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", w.Code)
	}
}
