package proxy

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBalancesNeedOnlyTheCallersAPIKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/usage" || r.URL.RawQuery != "" {
			http.Error(w, "only the API Key usage endpoint is allowed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer wallet-key":
			_, _ = fmt.Fprint(w, `{"isValid":true,"mode":"unrestricted","balance":12.5,"remaining":12.5,"unit":"USD","usage":{"total":{"actual_cost":2,"cost":99,"requests":4}}}`)
		case "Bearer quota-key":
			_, _ = fmt.Fprint(w, `{"isValid":true,"mode":"quota_limited","remaining":15,"unit":"USD","quota":{"limit":20,"used":5,"remaining":15},"usage":{"total":{"actual_cost":100,"requests":8}}}`)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":{"message":"invalid API Key"}}`)
		}
	}))
	defer upstream.Close()
	handler := New(upstream.URL, time.Second, 1<<20)
	status := httptest.NewRecorder()
	handler.ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var statusResult struct {
		Success bool `json:"success"`
		Data    struct {
			QuotaPerUnit float64 `json:"quota_per_unit"`
		} `json:"data"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &statusResult); err != nil {
		t.Fatal(err)
	}
	if status.Code != http.StatusOK || !statusResult.Success || statusResult.Data.QuotaPerUnit != 500000 {
		t.Fatalf("missing quota conversion metadata: %s", status.Body.String())
	}
	for _, key := range []struct {
		name      string
		remaining float64
		used      float64
	}{
		{"wallet-key", 12.5, 2},
		{"quota-key", 15, 5},
		{"wallet-key", 12.5, 2},
	} {
		paths := []string{
			"/api/usage/token/", "/api/user/self", "/api/user/token/status",
			"/dashboard/billing/subscription", "/v1/dashboard/billing/subscription",
			"/dashboard/billing/usage", "/v1/dashboard/billing/usage",
			"/api/channel/update_balance", "/api/channel/update_balance/1",
		}
		for _, path := range paths {
			t.Run(key.name+path, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.Header.Set("Authorization", "Bearer "+key.name)
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, r)
				if recorder.Code != http.StatusOK {
					t.Fatalf("status = %d, response = %s", recorder.Code, recorder.Body.String())
				}
				var result map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				data, _ := result["data"].(map[string]any)
				switch {
				case path == "/api/usage/token/":
					if result["code"] != true || data["total_available"] != key.remaining*500000 || data["total_used"] != key.used*500000 || data["total_granted"] != (key.remaining+key.used)*500000 {
						t.Fatalf("wrong quota conversion: %s", recorder.Body.String())
					}
				case path == "/api/user/self":
					if result["success"] != true || data["quota"] != key.remaining*500000 || data["used_quota"] != key.used*500000 || data["group"] != "Others" || data["id"] != nil || data["email"] != nil {
						t.Fatalf("wrong key balance summary: %s", recorder.Body.String())
					}
				case path == "/api/user/token/status":
					if result["object"] != "credit_summary" || result["total_available"] != key.remaining*500000 {
						t.Fatalf("wrong credit summary: %s", recorder.Body.String())
					}
				case strings.HasSuffix(path, "/subscription"):
					if result["hard_limit_usd"] != key.remaining+key.used || result["object"] != "billing_subscription" {
						t.Fatalf("wrong USD limit: %s", recorder.Body.String())
					}
				case strings.HasSuffix(path, "/usage"):
					if result["total_usage"] != key.used*100 {
						t.Fatalf("wrong cents conversion: %s", recorder.Body.String())
					}
				default:
					if result["success"] != true || result["balance"] != key.remaining {
						t.Fatalf("wrong channel balance: %s", recorder.Body.String())
					}
				}
				if recorder.Header().Get("Cache-Control") != "private, no-store" {
					t.Fatal("key balances must not be shared by intermediary caches")
				}
			})
		}
	}
}

func TestBalanceVariantsAndMissingData(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		want       float64
		wantSource string
		wantStatus int
	}{
		{"zero balance", `{"isValid":true,"balance":0,"unit":"USD"}`, 0, "wallet", 200},
		{"negative wallet", `{"isValid":true,"balance":-1,"unit":"USD"}`, -1, "wallet", 200},
		{"remaining preferred", `{"isValid":true,"balance":20,"remaining":3,"unit":"USD"}`, 3, "wallet", 200},
		{"quota fallback", `{"isValid":true,"quota":{"limit":20,"used":5,"remaining":15,"unit":"USD"}}`, 15, "key_quota", 200},
		{"rolling limits", `{"isValid":true,"mode":"quota_limited","rate_limits":[{"remaining":4,"used":1},{"remaining":2,"used":8}]}`, 2, "rate_limit", 200},
		{"subscription", `{"isValid":true,"remaining":4,"unit":"USD","subscription":{"daily_limit_usd":5,"daily_usage_usd":1}}`, 4, "subscription", 200},
		{"no finite subscription", `{"isValid":true,"remaining":-1,"subscription":{"daily_limit_usd":null}}`, 0, "", 502},
		{"missing balance", `{"isValid":true,"mode":"unrestricted"}`, 0, "", 502},
		{"malformed balance", `{"isValid":true,"remaining":"unknown"}`, 0, "", 502},
		{"unsupported units", `{"isValid":true,"remaining":8,"unit":"CNY"}`, 0, "", 502},
		{"unsupported quota units", `{"isValid":true,"quota":{"remaining":8,"unit":"CNY"}}`, 0, "", 502},
		{"invalid key", `{"isValid":false,"remaining":100}`, 0, "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer upstream.Close()
			recorder := httptest.NewRecorder()
			New(upstream.URL, time.Second, 1<<20).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/usage/token/", nil))
			var result map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			if tc.wantStatus != 200 {
				if result["code"] != false || result["success"] != false || result["data"] != nil {
					t.Fatalf("failure must not look like a balance: %s", recorder.Body.String())
				}
				return
			}
			data := result["data"].(map[string]any)
			if result["code"] != true || data["total_available"] != tc.want*500000 || data["balance_source"] != tc.wantSource {
				t.Fatalf("wrong balance: %s", recorder.Body.String())
			}
		})
	}
}

func TestMissingUsageIsNotReportedAsZeroSpending(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"isValid":true,"balance":10}`)
	}))
	defer upstream.Close()
	handler := New(upstream.URL, time.Second, 1<<20)
	for _, path := range []string{"/api/usage/token/", "/api/user/self", "/dashboard/billing/usage", "/dashboard/billing/subscription"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if strings.Contains(path, "/dashboard/") {
			if recorder.Code != 502 {
				t.Fatalf("unknown spending cannot produce a valid legacy response: %s", recorder.Body.String())
			}
		} else if recorder.Code != 200 || strings.Contains(recorder.Body.String(), `"total_used"`) || strings.Contains(recorder.Body.String(), `"used_quota"`) {
			t.Fatalf("unknown spending should be omitted: %s", recorder.Body.String())
		}
	}
}

func TestQuotaUnitAndLegacyUnitConversionsAgree(t *testing.T) {
	var input map[string]any
	if err := json.Unmarshal([]byte(`{"balance":0.000003,"usage":{"total":{"actual_cost":0.12}},"expires_at":"2027-01-01T00:00:00Z"}`), &input); err != nil {
		t.Fatal(err)
	}
	b, err := parseKeyBalance(input)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := balanceResponse(balanceToken, b)
	credit, _ := balanceResponse(balanceCredit, b)
	subscription, _ := balanceResponse(balanceSubscription, b)
	usage, _ := balanceResponse(balanceUsage, b)
	if token["data"].(map[string]any)["total_available"] != 2.0 {
		t.Fatalf("fractional quota must be rounded: %v", token)
	}
	if credit["expires_at"] != b.ExpiresAt*1000 || subscription["access_until"] != b.ExpiresAt {
		t.Fatal("expiry must use the units required by each endpoint")
	}
	remaining := subscription["hard_limit_usd"].(float64) - usage["total_usage"].(float64)/100
	if math.Abs(remaining-b.RemainingUSD) > 1e-12 {
		t.Fatalf("legacy endpoints disagree about remaining: %g", remaining)
	}
}

func TestBalanceFailuresPreserveAuthenticationAndRateLimits(t *testing.T) {
	for _, status := range []int{401, 403, 429, 503} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"error":{"message":"upstream failure"}}`)
		}))
		handler := New(upstream.URL, time.Second, 1<<20)
		for _, path := range []string{"/api/usage/token/", "/api/user/self", "/api/channel/update_balance/1"} {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if recorder.Code != status || !strings.Contains(recorder.Body.String(), `"code":false`) || recorder.Header().Get("Retry-After") != "10" {
				t.Fatalf("%s failure lost: %d %s", path, recorder.Code, recorder.Body.String())
			}
		}
		upstream.Close()
	}
}
