package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUnmatchedRequestsPreserveHTTPData(t *testing.T) {
	body := bytes.Repeat([]byte{0, 1, 255, 42}, 1024)
	tests := []struct{ method, uri string }{
		{"GET", "/"},
		{"GET", "/api/v1/user/profile?include=groups&include=keys"},
		{"POST", "/api/channel/custom-action?x=one&x=two"},
		{"PUT", "/uploads/a%2Fb.bin?x=%2F&x=a+b&empty="},
		{"DELETE", "/api/token/42"},
		{"OPTIONS", "/v1/chat/completions"},
	}
	for _, tc := range tests {
		t.Run(tc.method+tc.uri, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, _ := io.ReadAll(r.Body)
				if r.Method != tc.method || r.RequestURI != tc.uri || !bytes.Equal(got, body) || r.Header.Get("Authorization") != "Bearer native-key" {
					t.Errorf("request changed: method=%s URI=%s body length=%d", r.Method, r.RequestURI, len(got))
				}
				if r.Header.Get("X-Remove") != "" {
					t.Error("connection-specific request header forwarded")
				}
				w.Header().Add("Set-Cookie", "one=1; HttpOnly")
				w.Header().Add("Set-Cookie", "two=2; SameSite=Lax")
				w.Header().Set("Connection", "X-Remove-Response")
				w.Header().Set("X-Remove-Response", "private-hop")
				w.Header().Set("Access-Control-Allow-Origin", "https://client.example")
				w.Header().Set("Trailer", "X-Final")
				w.WriteHeader(http.StatusTeapot)
				_, _ = w.Write([]byte("unchanged upstream response"))
				w.Header().Set("X-Final", "finished")
			}))
			defer upstream.Close()
			server := httptest.NewServer(New(upstream.URL, time.Second, 8))
			defer server.Close()
			r, _ := http.NewRequest(tc.method, server.URL+tc.uri, bytes.NewReader(body))
			r.Header.Set("Authorization", "Bearer native-key")
			r.Header.Set("Connection", "X-Remove")
			r.Header.Set("X-Remove", "private-hop")
			response, err := server.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			got, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != http.StatusTeapot || string(got) != "unchanged upstream response" {
				t.Fatalf("response changed: status=%d body=%s error=%v", response.StatusCode, got, err)
			}
			if len(response.Header.Values("Set-Cookie")) != 2 || response.Header.Get("X-Remove-Response") != "" || response.Trailer.Get("X-Final") != "finished" || response.Header.Get("Access-Control-Allow-Origin") != "https://client.example" {
				t.Fatalf("response headers or trailers changed: %#v %#v", response.Header, response.Trailer)
			}
		})
	}
}

func TestNativeCodexModelsRemainUnmodified(t *testing.T) {
	manifest := `{"models":[{"slug":"codex-model","supported_reasoning_levels":["high"]}],"custom":"kept"}`
	for _, uri := range []string{
		"/models?client_version=0.147.0&feature=a&feature=b",
		"/models/?format=codex",
		"/v1/models?format=codex&client_version=0.147.0",
		"/v1/models/?client_version=0.200.0",
		"/backend-api/codex/models?client_version=0.147.0",
	} {
		t.Run(uri, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.RequestURI != uri {
					t.Errorf("Codex URI changed to %s", r.RequestURI)
				}
				w.Header().Set("ETag", `"native-manifest"`)
				_, _ = io.WriteString(w, manifest)
			}))
			defer upstream.Close()
			recorder := httptest.NewRecorder()
			New(upstream.URL, time.Second, 8).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, uri, nil))
			if recorder.Code != 200 || recorder.Body.String() != manifest || recorder.Header().Get("ETag") != `"native-manifest"` {
				t.Fatalf("Codex manifest changed: %s", recorder.Body.String())
			}
		})
	}
}

func TestRedirectIsReturnedWithoutFollowingIt(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/original-redirect" {
			t.Errorf("proxy followed redirect to %s", r.URL.Path)
		}
		w.Header().Set("Location", "/sign-in?next=%2Fapi%2Fv1")
		w.Header().Add("Set-Cookie", "redirect-session=opaque; HttpOnly")
		w.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = io.WriteString(w, "original redirect body")
	}))
	defer upstream.Close()
	recorder := httptest.NewRecorder()
	New(upstream.URL, time.Second, 8).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/original-redirect", nil))
	if recorder.Code != http.StatusTemporaryRedirect || recorder.Header().Get("Location") != "/sign-in?next=%2Fapi%2Fv1" || recorder.Body.String() != "original redirect body" || len(recorder.Header().Values("Set-Cookie")) != 1 {
		t.Fatalf("redirect changed: %d %#v %s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}

func TestForwardedHeadersReachBothRawAndConvertedEndpoints(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/user/profile", "/api/user/groups"} {
		for _, peer := range []struct{ remote, ip string }{{"192.0.2.10:53211", "192.0.2.10"}, {"[2001:db8::10]:53211", "2001:db8::10"}} {
			t.Run(endpoint+peer.remote, func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					want := map[string]string{
						"Authorization": "Bearer user-key", "Cookie": "session=opaque", "User-Agent": "native-client/1.0",
						"X-Forwarded-For": "203.0.113.4, 198.51.100.8, " + peer.ip,
						"X-Real-IP":       "203.0.113.4", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "api.example:8443",
						"X-Forwarded-Port": "8443", "X-Forwarded-Prefix": "/gateway",
						"Forwarded":        "for=203.0.113.4;proto=https;host=api.example",
						"CF-Connecting-IP": "203.0.113.4", "X-Request-Id": "original-request",
					}
					for name, value := range want {
						if got := r.Header.Get(name); got != value {
							t.Errorf("%s = %q, want %q", name, got, value)
						}
					}
					if r.Host != "api.example:8443" {
						t.Errorf("Host changed: %s", r.Host)
					}
					_, _ = io.WriteString(w, `{"object":"list","data":[]}`)
				}))
				defer upstream.Close()
				r := httptest.NewRequest(http.MethodGet, "http://api.example:8443"+endpoint, nil)
				r.RemoteAddr = peer.remote
				for name, value := range map[string]string{
					"Authorization": "Bearer user-key", "Cookie": "session=opaque", "User-Agent": "native-client/1.0",
					"X-Forwarded-For": "203.0.113.4, 198.51.100.8", "X-Real-IP": "203.0.113.4",
					"X-Forwarded-Proto": "https", "X-Forwarded-Host": "api.example:8443", "X-Forwarded-Port": "8443",
					"X-Forwarded-Prefix": "/gateway", "Forwarded": "for=203.0.113.4;proto=https;host=api.example",
					"CF-Connecting-IP": "203.0.113.4", "X-Request-Id": "original-request",
				} {
					r.Header.Set(name, value)
				}
				recorder := httptest.NewRecorder()
				New(upstream.URL, time.Second, 1<<20).ServeHTTP(recorder, r)
				if recorder.Code != 200 {
					t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
				}
			})
		}
	}
}

func TestStreamingIsFlushedAndOutlivesQueryTimeout(t *testing.T) {
	finish := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(finish) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-finish
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	defer release()
	server := httptest.NewServer(New(upstream.URL, 100*time.Millisecond, 8))
	defer server.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get(server.URL + "/v1/responses")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	first, err := reader.ReadString('\n')
	if err != nil || first != "data: first\n" {
		t.Fatalf("first event was buffered: %q, %v", first, err)
	}
	time.Sleep(200 * time.Millisecond)
	release()
	rest, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(rest), "data: [DONE]") {
		t.Fatalf("stream terminated after the query timeout: %q, %v", rest, err)
	}
}

func TestClosingStreamCancelsUpstream(t *testing.T) {
	cancelled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	defer upstream.Close()
	server := httptest.NewServer(New(upstream.URL, time.Second, 8))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/custom-stream", nil)
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("disconnect did not cancel the upstream request")
	}
}

func TestWebSocketUpgradeAndBidirectionalFrames(t *testing.T) {
	key := "dGhlIHNhbXBsZSBub25jZQ=="
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/v1/responses?model=codex" || r.Header.Get("Authorization") != "Bearer websocket-key" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "upgrade request changed", http.StatusBadRequest)
			return
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: %s\r\nSec-WebSocket-Protocol: codex\r\n\r\n", base64.StdEncoding.EncodeToString(digest[:]))
		_ = rw.Flush()
		var head [2]byte
		if _, err := io.ReadFull(rw, head[:]); err != nil {
			t.Error(err)
			return
		}
		length := int(head[1] & 0x7f)
		if head[0] != 0x81 || head[1]&0x80 == 0 || length > 125 {
			t.Error("unexpected client frame")
			return
		}
		payload := make([]byte, 4+length)
		if _, err := io.ReadFull(rw, payload); err != nil {
			t.Error(err)
			return
		}
		for i := range length {
			payload[4+i] ^= payload[i%4]
		}
		_, _ = rw.Write(append([]byte{0x81, byte(length)}, payload[4:]...))
		_ = rw.Flush()
	}))
	defer upstream.Close()
	server := httptest.NewServer(New(upstream.URL, time.Second, 8))
	defer server.Close()
	serverURL, _ := url.Parse(server.URL)
	conn, err := net.DialTimeout("tcp", serverURL.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = fmt.Fprintf(conn, "GET /v1/responses?model=codex HTTP/1.1\r\nHost: api.example\r\nAuthorization: Bearer websocket-key\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: codex\r\n\r\n", key)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Sec-WebSocket-Protocol") != "codex" {
		t.Fatalf("upgrade failed: %s", response.Status)
	}
	payload := []byte("hello")
	mask := []byte{1, 2, 3, 4}
	frame := append([]byte{0x81, 0x80 | byte(len(payload))}, mask...)
	for i, value := range payload {
		frame = append(frame, value^mask[i%4])
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 2+len(payload))
	if _, err := io.ReadFull(reader, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, append([]byte{0x81, byte(len(payload))}, payload...)) {
		t.Fatalf("websocket frame changed: %v", got)
	}
}
