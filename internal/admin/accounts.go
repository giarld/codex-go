package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"codex-go/internal/proxy"
	"codex-go/internal/quota"
)

type quotaView struct {
	proxy.PlanQuota
	Codex *quota.State `json:",omitempty"`
}

func (s *Server) quotaSnapshot(id string) (quotaView, bool) {
	q, ok := s.native.PlanQuota(id)
	c := s.quota.State(id)
	return quotaView{q, c}, ok || c != nil
}

func (s *Server) accountAction(w http.ResponseWriter, r *http.Request, action string, in command) {
	var err error
	ctx, cancel := context.WithTimeout(r.Context(), 28*time.Second)
	defer cancel()
	switch action {
	case "account/primary-quota":
		if in.ID != "" {
			reject(w, 400, "主账号由 Codex 客户端管理")
			return
		}
		// Do not hold the linked profiles' lock while the client checks usage.
		if !s.primaryMu.TryLock() {
			reject(w, 409, "正在查询主账号额度，请稍后刷新")
			return
		}
		defer s.primaryMu.Unlock()
		q, e := s.readPrimary(ctx, string(s.home))
		if e != nil {
			reject(w, 409, e.Error())
			return
		}
		reply(w, 200, q)
		return
	case "account/start":
		if !in.Confirm || in.ID != "" {
			err = errors.New("请确认关联 Codex 账号")
			break
		}
		var id, address string
		id, err = s.accounts.Draft(in.Name)
		if err == nil {
			address, err = s.quota.Start(id)
			if err == nil {
				reply(w, 200, map[string]string{"ID": id, "URL": address})
				return
			}
			s.accounts.CancelDraft(id)
		}
	case "account/rename":
		err = s.accounts.Rename(in.ID, in.Name)
	case "account/quota-start", "account/quota-confirm", "account/quota-refresh", "account/quota-disconnect":
		if !in.Confirm {
			err = errors.New("请先确认账号操作")
			break
		}
		switch action {
		case "account/quota-start":
			var address string
			address, err = s.quota.Start(in.ID)
			if err == nil {
				reply(w, 200, map[string]string{"URL": address})
				return
			}
		case "account/quota-confirm":
			if in.Challenge == "" {
				err = errors.New("请确认登录账号")
				break
			}
			err = s.quota.Refresh(ctx, in.ID, in.Challenge)
			if err == nil {
				s.native.ForgetPlanQuota(in.ID)
			}
		case "account/quota-refresh":
			err = s.quota.Refresh(ctx, in.ID, "")
		case "account/quota-disconnect":
			err = s.quota.Disconnect(ctx, in.ID)
			if err == nil {
				s.native.ForgetPlanQuota(in.ID)
			}
		}
		if err == nil {
			q, _ := s.quotaSnapshot(in.ID)
			reply(w, 200, q)
			return
		}
	case "account/quota":
		// Read only the selected account's last observation. Never request
		// inference, refresh OAuth, or fetch the model list for this action.
		views, _ := s.accounts.Views()
		for _, a := range views {
			if a.ID == in.ID {
				q, _ := s.quotaSnapshot(a.ID)
				reply(w, 200, q)
				return
			}
		}
		err = errors.New("关联账号不存在，请刷新后重试")
	case "account/models":
		err = s.quota.RefreshModels(ctx, in.ID)
	case "account/remove":
		if !in.Confirm {
			err = errors.New("请确认解除关联")
			break
		}
		revoked, e := s.quota.Remove(ctx, in.ID, s.accounts.Remove)
		if e == nil {
			s.native.ForgetPlanQuota(in.ID)
			reply(w, 200, map[string]bool{"revoked": revoked})
			return
		}
		err = e
	default:
		err = errors.New("不支持该操作")
	}
	if err != nil {
		reject(w, 409, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state(w)
}
