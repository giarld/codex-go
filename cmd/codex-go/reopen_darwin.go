package main

import (
	"errors"
	"io"
	"net"
	"os"
	"time"

	"codex-go/internal/config"
	"golang.org/x/sys/unix"
)

// The socket is bound before publishing the encrypted marker. Use a short
// path even for deep CODEX_GO_HOME directories and a new name per instance.
func reopenPath(addr, marker string) string {
	return "/tmp/codex-go-" + config.Revision([]byte(addr+"\n"+marker)) + ".sock"
}

// SIGKILL skips UnixListener.Close. Only reclaim the previous instance's
// socket, while holding the startup lock and the TCP port. Never scan /tmp.
func cleanupStaleReopen(addr, marker string) {
	path := reopenPath(addr, marker)
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK || st.Uid != uint32(os.Geteuid()) {
		return
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		conn.Close()
		return
	}
	if errors.Is(err, unix.ECONNREFUSED) {
		var current unix.Stat_t
		if unix.Lstat(path, &current) == nil && current.Dev == st.Dev && current.Ino == st.Ino {
			_ = os.Remove(path)
		}
	}
}

func sameUser(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		ok = err == nil && cred.Uid == uint32(os.Geteuid())
	})
	return err == nil && ok
}

// No URL, ticket, key or caller-supplied destination crosses this socket.
// The only supported operation is the equivalent of the tray's Open action.
func listenReopen(addr, marker string) (*net.UnixListener, error) {
	path := reopenPath(addr, marker)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func serveReopen(ln *net.UnixListener, open func() error) {
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		c.SetDeadline(time.Now().Add(2 * time.Second))
		var request [4]byte
		if sameUser(c) {
			if _, err := io.ReadFull(c, request[:]); err == nil && string(request[:]) == "open" {
				c.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if open() == nil {
					c.Write([]byte("ok"))
				} else {
					c.Write([]byte("no"))
				}
			}
		}
		c.Close()
	}
}

// A missing listener can be an older gateway. After sending the request
// never retry via Keychain: the browser may already be opening.
func requestReopen(addr, marker string) (handled bool, err error) {
	conn, err := net.DialTimeout("unix", reopenPath(addr, marker), time.Second)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ECONNREFUSED) {
			return false, nil
		}
		return true, errors.New("无法连接当前用户的网关，请从菜单栏打开管理台")
	}
	defer conn.Close()
	c := conn.(*net.UnixConn)
	if !sameUser(c) {
		return true, errors.New("当前网关不属于本机用户")
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var reply [2]byte
	if _, err := c.Write([]byte("open")); err == nil {
		if _, err := io.ReadFull(c, reply[:]); err == nil && string(reply[:]) == "ok" {
			return true, nil
		}
	}
	return true, errors.New("网关未能确认打开管理台，请检查默认浏览器或从菜单栏重试")
}
