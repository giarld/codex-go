package quota

import (
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"codex-go/internal/proxy"
	"codex-go/internal/subscription"
)

type account struct{ Type, Email, WorkspaceName, PlanType string }
type window struct {
	UsedPercent                  *float64
	WindowDurationMins, ResetsAt int64
}
type bucket struct {
	LimitID, PlanType  string
	Primary, Secondary *window
	Credits            *struct {
		Balance   *string
		Unlimited bool
	}
}
type usage struct {
	AccountID           string
	plan                string
	RateLimits          bucket
	RateLimitsByLimitID map[string]bucket
}

func (w *window) asQuota(at time.Time) *proxy.QuotaWindow {
	if w == nil {
		return nil
	}
	return &proxy.QuotaWindow{Used: w.UsedPercent, Minutes: w.WindowDurationMins, ResetAt: w.ResetsAt, ObservedAt: at}
}
func (u usage) limits() *proxy.PlanQuota {
	q := &proxy.PlanQuota{At: time.Now()}
	main := u.RateLimits
	if b, ok := u.RateLimitsByLimitID["codex"]; ok {
		main = b
	}
	q.AddWindows(main.LimitID, main.Primary.asQuota(q.At), main.Secondary.asQuota(q.At))
	if c := main.Credits; c != nil && c.Balance != nil && !c.Unlimited {
		if v, err := strconv.ParseFloat(strings.TrimSpace(*c.Balance), 64); err == nil && v >= 0 && !math.IsInf(v, 0) {
			q.Balance = &v
			q.BalanceAt = q.At
		}
	}
	var ids []string
	for id := range u.RateLimitsByLimitID {
		if id != "codex" && strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		b := u.RateLimitsByLimitID[id]
		q.AddWindows(id, b.Primary.asQuota(q.At), b.Secondary.asQuota(q.At))
	}
	return q
}
func readAccount(c client) (account, error) {
	var r struct{ Account account }
	if c.call("account/read", map[string]bool{"refreshToken": false}, &r) != nil || r.Account.Type != "chatgpt" || r.Account.Email == "" {
		return account{}, errCLI
	}
	return r.Account, nil
}

var errMismatch = errors.New("Codex 登录账号或工作区已变化，请重新登录此账号")

// Use only the plan reported for this workspace. Do not infer a tier from
// quota duration, balances, or a model-specific meter.
func planType(values ...string) string {
	for _, value := range values {
		switch plan := strings.ToLower(strings.TrimSpace(value)); plan {
		case "free", "go", "plus", "prolite", "pro", "promax", "team", "business", "enterprise", "edu":
			return plan
		case "pro_lite", "pro-lite", "pro lite":
			return "prolite"
		case "pro_max", "pro-max", "pro max":
			return "promax"
		}
	}
	return ""
}

func verifiedPlan(c client, identity subscription.QuotaIdentity) (string, error) {
	a, err := readAccount(c)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(a.Email, identity.Email) || a.WorkspaceName != identity.Workspace {
		return "", errMismatch
	}
	return planType(a.PlanType), nil
}

var errUsage = errors.New("Codex 额度读取失败，请检查网络和登录状态后刷新")

func readUsage(c client, identity subscription.QuotaIdentity) (usage, error) {
	plan, err := verifiedPlan(c, identity)
	if err != nil {
		return usage{}, err
	}
	u, err := readLimits(c, plan)
	if err == nil && identity.AccountID != "" && identity.AccountID != u.AccountID {
		return usage{}, errMismatch
	}
	return u, err
}

func readLimits(c client, plan string) (usage, error) {
	var u usage
	if c.call("account/rateLimits/read", map[string]bool{"excludeResetCreditDetails": true}, &u) != nil {
		return usage{plan: plan}, errUsage
	}
	u.plan = planType(u.RateLimitsByLimitID["codex"].PlanType, u.RateLimits.PlanType, plan)
	return u, nil
}
