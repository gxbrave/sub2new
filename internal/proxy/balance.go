package proxy

import (
	"fmt"
	"math"
	"net/http"
	"strings"
)

type balanceView uint8

const (
	balanceToken balanceView = iota
	balanceSelf
	balanceCredit
	balanceSubscription
	balanceUsage
	balanceChannel
)

func resolveBalance(path string) (balanceView, bool) {
	switch strings.TrimSuffix(path, "/") {
	case "/api/usage/token":
		return balanceToken, true
	case "/api/user/self":
		return balanceSelf, true
	case "/api/user/token/status":
		return balanceCredit, true
	case "/dashboard/billing/subscription", "/v1/dashboard/billing/subscription":
		return balanceSubscription, true
	case "/dashboard/billing/usage", "/v1/dashboard/billing/usage":
		return balanceUsage, true
	case "/api/channel/update_balance", "/api/channel/update_balance/1":
		return balanceChannel, true
	default:
		return 0, false
	}
}

// Balance information is restricted to what /v1/usage reveals to this API Key.
// It cannot be used to retrieve the account owner's identity or manage keys.
type keyBalance struct {
	RemainingUSD float64
	UsedUSD      *float64
	Requests     *float64
	ExpiresAt    int64
	Source       string
}

func (h *Handler) serveBalance(w http.ResponseWriter, r *http.Request, view balanceView) {
	value, ok := h.requestKeyJSON(w, r, "/v1/usage")
	if !ok {
		return
	}
	if valid, exists := value["isValid"].(bool); exists && !valid {
		writeKeyError(w, http.StatusUnauthorized, "Sub2API reports this API Key as invalid")
		return
	}
	balance, err := parseKeyBalance(value)
	if err != nil {
		writeKeyError(w, http.StatusBadGateway, err.Error())
		return
	}
	response, err := balanceResponse(view, balance)
	if err != nil {
		writeKeyError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func parseKeyBalance(value map[string]any) (keyBalance, error) {
	b := keyBalance{Source: "key", ExpiresAt: timeValue(value["expires_at"])}
	remaining := finiteNumber(value["remaining"])
	quota, _ := value["quota"].(map[string]any)
	subscription, _ := value["subscription"].(map[string]any)
	if quota != nil {
		b.Source = "key_quota"
		b.UsedUSD = finiteNumber(quota["used"])
		if remaining == nil {
			remaining = finiteNumber(quota["remaining"])
		}
		if b.UsedUSD == nil && remaining != nil {
			if limit := finiteNumber(quota["limit"]); limit != nil && *limit >= *remaining {
				used := *limit - *remaining
				b.UsedUSD = &used
			}
		}
	} else if _, exists := value["balance"]; exists {
		b.Source = "wallet"
		if remaining == nil {
			remaining = finiteNumber(value["balance"])
		}
	} else if subscription != nil {
		b.Source = "subscription"
		// Sub2API uses -1 for subscriptions without a finite spending limit.
		// A negative wallet balance is valid and must not be mistaken for it.
		if remaining != nil && *remaining == -1 {
			return b, fmt.Errorf("Sub2API reports an unlimited subscription without a finite balance")
		}
	}

	// A Key with only rolling limits has no top-level remaining value.
	// Report its tightest window, clearly identified as a rate-limit balance.
	if remaining == nil {
		windows, _ := value["rate_limits"].([]any)
		for _, raw := range windows {
			window, _ := raw.(map[string]any)
			if amount := finiteNumber(window["remaining"]); amount != nil && (remaining == nil || *amount < *remaining) {
				remaining = amount
				b.UsedUSD = finiteNumber(window["used"])
				b.Source = "rate_limit"
			}
		}
	}
	if remaining == nil {
		return b, fmt.Errorf("Sub2API /v1/usage did not provide a finite remaining balance")
	}
	b.RemainingUSD = *remaining
	unit := stringValue(value["unit"])
	if unit == "" && quota != nil {
		unit = stringValue(quota["unit"])
	}
	if unit != "" && unit != "USD" {
		return b, fmt.Errorf("unsupported Sub2API balance unit %q", unit)
	}

	if usage, ok := value["usage"].(map[string]any); ok {
		if total, ok := usage["total"].(map[string]any); ok {
			if b.UsedUSD == nil && b.Source != "rate_limit" {
				// actual_cost is the charged amount. cost can be a different
				// reference price and must not silently replace it.
				b.UsedUSD = finiteNumber(total["actual_cost"])
			}
			b.Requests = finiteNumber(total["requests"])
		}
	}
	if b.ExpiresAt == 0 && subscription != nil {
		b.ExpiresAt = timeValue(subscription["expires_at"])
	}
	if b.UsedUSD != nil && *b.UsedUSD < 0 {
		return b, fmt.Errorf("Sub2API returned a negative used amount")
	}
	if math.Abs(b.RemainingUSD) > float64(math.MaxInt64)/quotaPerDollar || (b.UsedUSD != nil && *b.UsedUSD > float64(math.MaxInt64)/quotaPerDollar-math.Max(0, b.RemainingUSD)) {
		return b, fmt.Errorf("Sub2API balance exceeds the supported quota range")
	}
	return b, nil
}

func finiteNumber(value any) *float64 {
	n, ok := numberValue(value)
	if !ok || math.IsInf(n, 0) || math.IsNaN(n) {
		return nil
	}
	return &n
}

func balanceResponse(view balanceView, b keyBalance) (map[string]any, error) {
	available := math.Round(b.RemainingUSD * quotaPerDollar)
	switch view {
	case balanceToken, balanceCredit:
		object := "token_usage"
		if view == balanceCredit {
			object = "credit_summary"
		}
		data := map[string]any{
			"object": object, "name": exposedGroup, "group": exposedGroup,
			"total_available": available, "unlimited_quota": false,
			"expires_at": b.ExpiresAt, "balance_source": b.Source,
		}
		if b.UsedUSD != nil {
			used := math.Round(*b.UsedUSD * quotaPerDollar)
			data["total_used"] = used
			data["total_granted"] = available + used
		}
		if view == balanceCredit {
			data["expires_at"] = b.ExpiresAt * 1000
			return data, nil
		}
		return map[string]any{"success": true, "code": true, "message": "ok", "data": data}, nil
	case balanceSelf:
		data := map[string]any{"group": exposedGroup, "quota": available, "balance_source": b.Source}
		if b.UsedUSD != nil {
			data["used_quota"] = math.Round(*b.UsedUSD * quotaPerDollar)
		}
		if b.Requests != nil {
			data["request_count"] = *b.Requests
		}
		return map[string]any{"success": true, "message": "", "data": data}, nil
	case balanceSubscription, balanceUsage:
		// These legacy endpoints are normally combined by clients to compute
		// remaining = hard_limit_usd - total_usage/100. Both amounts must be
		// known; supplying an invented used amount would misreport spending.
		if b.UsedUSD == nil {
			return nil, fmt.Errorf("Sub2API did not provide used totals for legacy billing endpoints; use /api/usage/token/ for the available balance")
		}
		if view == balanceUsage {
			return map[string]any{"object": "list", "total_usage": *b.UsedUSD * 100}, nil
		}
		total := b.RemainingUSD + *b.UsedUSD
		return map[string]any{
			"object": "billing_subscription", "has_payment_method": true,
			"soft_limit_usd": total, "hard_limit_usd": total, "system_hard_limit_usd": total,
			"access_until": b.ExpiresAt,
		}, nil
	case balanceChannel:
		return map[string]any{"success": true, "message": "", "balance": b.RemainingUSD, "balance_source": b.Source}, nil
	default:
		return nil, fmt.Errorf("unsupported balance view")
	}
}
