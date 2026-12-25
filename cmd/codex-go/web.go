package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"codex-go/internal/admin"
	"codex-go/internal/config"
	"codex-go/internal/integration"
	"codex-go/internal/proxy"
	"codex-go/internal/secure"
	"codex-go/internal/startup"
)

func presentWeb(addr, key string, open bool, out output) error {
	link := "http://" + addr + "/admin#" + admin.Ticket(key)
	if !open || out.json {
		out.print(link, map[string]string{"url": link})
		return nil
	}
	if err := browse(link); err != nil {
		return errors.New("无法打开默认浏览器，请运行 codex-go web --no-open 获取登录链接")
	}
	return nil
}

func serveWeb(dir string, home integration.Home, out output, background bool) error {
	g, err := proxy.NewManaged(filepath.Join(dir, "config.toml"), rand.Text()+rand.Text())
	if err != nil {
		return err
	}
	runtimeFile := filepath.Join(dir, instanceFile)
	var protected string
	defer func() {
		// restart waits for the marker to disappear. Flush the final usage
		// snapshot before allowing the next instance to read it.
		g.Close()
		if protected != "" {
			// Another instance may already own the port while we drain.
			if current, err := os.ReadFile(runtimeFile); err == nil && string(current) == protected {
				_ = os.Remove(runtimeFile)
			}
		}
	}()
	ln, err := net.Listen("tcp4", g.Addr())
	if err != nil {
		if key, e := verifiedWebKey(dir, g.Addr()); e == nil {
			if background {
				return nil
			}
			return presentWeb(g.Addr(), key, false, out)
		}
		return errors.New("网关端口已被占用，请先退出旧服务，或检查 .codex-go 的端口配置")
	}
	defer ln.Close()
	root := rand.Text() + rand.Text()
	protected, err = secure.Seal("web/"+g.Addr(), root)
	if err != nil {
		return err
	}
	if err = config.WriteAtomic(runtimeFile, []byte(protected)); err != nil {
		return err
	}
	app := admin.New(g, home, root, version, startup.New(dir, string(home)))
	defer app.Close()
	srv := &http.Server{Handler: app, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ln)
		cancel()
	}()
	go func() {
		select {
		case <-ctx.Done():
		case <-g.Done():
			cancel()
		}
	}()
	if !background {
		presentWeb(g.Addr(), root, false, out)
	}
	// Only the listener owner runs a tray. AppKit needs the main OS thread.
	if background && os.Getenv("CODEX_GO_NO_TRAY") != "1" {
		runTray(ctx, g.Addr(), func() error {
			return presentWeb(g.Addr(), root, true, output{})
		}, g.Stop)
	}
	<-ctx.Done()
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := srv.Shutdown(shutdown); err != nil {
		return srv.Close()
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

const instanceFile = ".web-instance"

// Never send the process key. Require a fresh proof before issuing a ticket.
func verifiedWebKey(dir, addr string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, instanceFile))
	if err != nil {
		return "", err
	}
	key, err := secure.Open("web/"+addr, string(b))
	if err != nil || !verify("http://"+addr+"/admin", key) {
		return "", errors.New("无法验证当前 Web 网关，请检查配置目录、端口和运行用户")
	}
	return key, nil
}

func verify(base, key string) bool {
	nonce := rand.Text()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/proof", nil)
	req.Header.Set("X-Challenge", nonce)
	tr := http.Transport{DisableKeepAlives: true}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	proof, err := io.ReadAll(io.LimitReader(res.Body, 100))
	return err == nil && res.StatusCode == 200 && hmac.Equal(proof, []byte(admin.Proof(key, nonce)))
}
