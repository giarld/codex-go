package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Probe is called only from an explicit local management action. Never send
// prompts, forward response bodies to the browser, or follow redirects.
func (p Provider) Probe(ctx context.Context, id string, fetch bool, gatewayPort int) ([]string, error) {
	tr, err := p.NewTransport(gatewayPort, true)
	if err != nil {
		return nil, err
	}
	defer tr.CloseIdleConnections()
	key, err := p.Key(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(p.BaseURL, "/")+"/models", nil)
	if err != nil {
		return nil, errors.New("地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	res, err := tr.RoundTrip(req)
	if err != nil {
		return nil, NetworkError(err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("模型列表接口返回 HTTP %d", res.StatusCode)
	}
	if !fetch {
		return []string{}, nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20+1))
	var result struct {
		Data   []struct{ ID string }
		Models []struct {
			Slug string
			ID   string
		}
	}
	if err != nil || len(b) > 4<<20 || json.Unmarshal(b, &result) != nil {
		return nil, errors.New("模型列表过大或格式不正确")
	}
	ids := []string{}
	for _, x := range result.Data {
		if modelID.MatchString(x.ID) {
			ids = append(ids, x.ID)
		}
	}
	for _, x := range result.Models {
		v := x.Slug
		if v == "" {
			v = x.ID
		}
		if modelID.MatchString(v) {
			ids = append(ids, v)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return nil, errors.New("没有找到可选模型，可手动添加")
	}
	if len(ids) > 2000 {
		return nil, errors.New("模型数量超过 2000，请手动添加")
	}
	return ids, nil
}
