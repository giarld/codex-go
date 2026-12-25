package quota

import (
	"context"
	"errors"

	"codex-go/internal/proxy"
)

// Primary contains only display data for the current desktop login. It is
// never stored in the subscription vault or used to authorize a route.
type Primary struct {
	Plan   string
	Limits *proxy.PlanQuota `json:",omitempty"`
	Error  string           `json:",omitempty"`
}

func ReadPrimary(ctx context.Context, home string) (Primary, error) {
	exe := findCLI()
	if exe == "" {
		return Primary{}, errors.New("未找到官方 Codex，请安装 Codex 桌面版或 CLI")
	}
	c, err := startCLI(ctx, exe, home, true)
	if err != nil {
		return Primary{}, errors.New("无法连接本机 Codex，请检查客户端后重试")
	}
	defer c.close()
	return primarySnapshot(c)
}

func primarySnapshot(c client) (Primary, error) {
	// Prefer one authoritative snapshot. A secondary account lookup may
	// require workspace discovery, which can fail independently of usage.
	u, usageErr := readLimits(c, "")
	result := Primary{Plan: u.plan}
	if usageErr == nil {
		result.Limits = u.limits()
		if result.Plan != "" {
			return result, nil
		}
	}
	var r struct {
		Account struct{ Type, PlanType string }
	}
	if err := c.call("account/read", map[string]bool{"refreshToken": false}, &r); err != nil {
		if result.Limits != nil {
			return result, nil
		}
		return Primary{}, errors.New("无法读取主账号，请检查 Codex 客户端的登录状态")
	}
	if r.Account.Type != "chatgpt" {
		return Primary{}, errors.New("请在 Codex 客户端使用 ChatGPT 账号登录")
	}
	result.Plan = planType(r.Account.PlanType)
	if usageErr != nil {
		result.Error = "主账号额度暂时无法读取，请检查网络和客户端登录状态后重试"
	}
	return result, nil
}
