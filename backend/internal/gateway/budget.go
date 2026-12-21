package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/store"
)

var ErrBudgetExceeded = errors.New("budget limit exceeded")

type BudgetStatus struct {
	SessionUSD    float64              `json:"session_usd"`
	SessionTokens int64                `json:"session_tokens"`
	DailyUSD      float64              `json:"daily_usd"`
	MonthlyUSD    float64              `json:"monthly_usd"`
	Caps          config.BudgetsConfig `json:"caps"`
	Exceeded      bool                 `json:"exceeded"`
	Reason        string               `json:"reason,omitempty"`
}

func isLocalDriver(driver string) bool {
	switch strings.ToLower(driver) {
	case "llamacpp", "vllm", "ollama":
		return true
	default:
		return false
	}
}

// EstimateCostUSD returns 0 for local GPU drivers and deterministic per-1M-token
// USD estimates for cloud providers.
func EstimateCostUSD(driver, model string, inputTok, outputTok, cachedTok int64) float64 {
	if isLocalDriver(driver) {
		return 0
	}
	var inRate, outRate, cacheRate float64
	lm := strings.ToLower(model)
	switch strings.ToLower(driver) {
	case "anthropic":
		if strings.Contains(lm, "haiku") {
			inRate, outRate, cacheRate = 0.80, 4.00, 0.08
		} else if strings.Contains(lm, "opus") {
			inRate, outRate, cacheRate = 15.00, 75.00, 1.50
		} else {
			inRate, outRate, cacheRate = 3.00, 15.00, 0.30
		}
	case "gemini":
		if strings.Contains(lm, "pro") {
			inRate, outRate, cacheRate = 1.25, 10.00, 0.31
		} else {
			inRate, outRate, cacheRate = 0.15, 0.60, 0.04
		}
	default: // openai
		if strings.Contains(lm, "mini") || strings.Contains(lm, "nano") {
			inRate, outRate, cacheRate = 0.40, 1.60, 0.10
		} else {
			inRate, outRate, cacheRate = 2.50, 10.00, 0.625
		}
	}
	billableIn := inputTok - cachedTok
	if billableIn < 0 {
		billableIn = 0
	}
	return (float64(billableIn)*inRate + float64(cachedTok)*cacheRate + float64(outputTok)*outRate) / 1_000_000.0
}

func budgetWindowStarts(now time.Time) (dayNS, monthNS int64) {
	utc := now.UTC()
	dayStart := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	return dayStart.UnixNano(), monthStart.UnixNano()
}

func (s *Service) BudgetSnapshot(ctx context.Context, sessionID string) (BudgetStatus, error) {
	st := BudgetStatus{Caps: s.cfg.Budgets}
	if s.store == nil {
		return st, nil
	}
	dayNS, monthNS := budgetWindowStarts(time.Now())
	usage, err := s.store.QueryBudgetUsage(ctx, sessionID, dayNS, monthNS)
	if err != nil {
		return st, err
	}
	st.SessionUSD = usage.SessionUSD
	st.SessionTokens = usage.SessionTokens
	st.DailyUSD = usage.DailyUSD
	st.MonthlyUSD = usage.MonthlyUSD
	st.Exceeded, st.Reason = evaluateBudgetCaps(st.Caps, usage)
	return st, nil
}

func evaluateBudgetCaps(caps config.BudgetsConfig, u store.BudgetUsageSummary) (bool, string) {
	if caps.PerSessionUSD > 0 && u.SessionUSD >= caps.PerSessionUSD {
		return true, fmt.Sprintf("session USD %.4f >= cap %.4f", u.SessionUSD, caps.PerSessionUSD)
	}
	if caps.PerSessionMaxTokens > 0 && u.SessionTokens >= caps.PerSessionMaxTokens {
		return true, fmt.Sprintf("session tokens %d >= cap %d", u.SessionTokens, caps.PerSessionMaxTokens)
	}
	if caps.DailyUSD > 0 && u.DailyUSD >= caps.DailyUSD {
		return true, fmt.Sprintf("daily USD %.4f >= cap %.4f", u.DailyUSD, caps.DailyUSD)
	}
	if caps.MonthlyUSD > 0 && u.MonthlyUSD >= caps.MonthlyUSD {
		return true, fmt.Sprintf("monthly USD %.4f >= cap %.4f", u.MonthlyUSD, caps.MonthlyUSD)
	}
	return false, ""
}

func (s *Service) enforceBudget(ctx context.Context, sessionID string, candidates []routeCandidate) ([]routeCandidate, error) {
	caps := s.cfg.Budgets
	if s.store == nil || (caps.PerSessionUSD <= 0 && caps.DailyUSD <= 0 && caps.MonthlyUSD <= 0 && caps.PerSessionMaxTokens <= 0) {
		return candidates, nil
	}
	status, err := s.BudgetSnapshot(ctx, sessionID)
	if err != nil {
		return candidates, nil
	}
	if !status.Exceeded {
		return candidates, nil
	}

	action := caps.OnExceed
	if action == "" {
		action = "deny_cloud_allow_local"
	}
	switch action {
	case "deny":
		s.publish("budget.exceeded", "", sessionID, "", map[string]any{
			"reason":      status.Reason,
			"on_exceed":   action,
			"session_usd": status.SessionUSD,
			"daily_usd":   status.DailyUSD,
			"monthly_usd": status.MonthlyUSD,
		})
		return nil, fmt.Errorf("%w: %s", ErrBudgetExceeded, status.Reason)
	case "deny_cloud_allow_local":
		var localOnly []routeCandidate
		for _, c := range candidates {
			if isLocalDriver(c.laneCfg.Driver) {
				localOnly = append(localOnly, c)
			}
		}
		s.publish("budget.warning", "", sessionID, "", map[string]any{
			"reason":             status.Reason,
			"on_exceed":          action,
			"local_lanes_remain": len(localOnly),
		})
		if len(localOnly) == 0 {
			return nil, fmt.Errorf("%w: %s (no local lane available)", ErrBudgetExceeded, status.Reason)
		}
		return localOnly, nil
	case "warn":
		s.publish("budget.warning", "", sessionID, "", map[string]any{
			"reason":    status.Reason,
			"on_exceed": action,
		})
		return candidates, nil
	default:
		return nil, fmt.Errorf("%w: invalid on_exceed %q", ErrBudgetExceeded, action)
	}
}

func (s *Service) recordBudget(ctx context.Context, traceID, sessionID string, totalTokens int64, costUSD float64) {
	if s.store == nil || (totalTokens <= 0 && costUSD <= 0) {
		return
	}
	now := time.Now().UnixNano()
	_ = s.store.RecordBudgetLedger(ctx, store.BudgetEntryRecord{
		Scope:       "global",
		TraceID:     traceID,
		TokensTotal: totalTokens,
		CostUSD:     costUSD,
		CreatedAtNS: now,
	})
	if sessionID != "" {
		_ = s.store.RecordBudgetLedger(ctx, store.BudgetEntryRecord{
			Scope:       "session:" + sessionID,
			TraceID:     traceID,
			TokensTotal: totalTokens,
			CostUSD:     costUSD,
			CreatedAtNS: now,
		})
	}
}
