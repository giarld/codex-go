package proxy

import (
	"errors"
	"os"

	"codex-go/internal/config"
	"github.com/pelletier/go-toml/v2"
)

func (g *Gateway) ConfigPath() string     { return g.path }
func (g *Gateway) Config() *config.Config { return g.active.Load().cfg }
func (g *Gateway) Stop()                  { g.stop.Do(func() { close(g.done) }) }
func (g *Gateway) Save(file config.File, expected string) error {
	g.reload.Lock()
	defer g.reload.Unlock()
	b, err := toml.Marshal(file)
	if err != nil {
		return errors.New("配置编码失败")
	}
	cfg, err := config.Parse(b)
	if err != nil {
		return err
	}
	if cfg.Server.Addr() != g.Addr() {
		return errors.New("不能在运行中更改监听端口")
	}
	next, err := build(cfg, g.token, false)
	if err != nil {
		return err
	}
	before, err := os.ReadFile(g.path)
	if err != nil {
		return err
	}
	if expected != g.Config().Revision || config.Revision(before) != expected {
		return errors.New("配置已被其他窗口或编辑器修改，请重新载入配置")
	}
	if err = config.WriteAtomic(g.path+".bak", before); err != nil {
		return err
	}
	if err = config.WriteAtomic(g.path, b); err != nil {
		return err
	}
	old := g.active.Load()
	next.origins = old.origins
	next.history = old.history
	g.active.Swap(next).closeIdle()
	return nil
}
