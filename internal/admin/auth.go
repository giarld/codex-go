package admin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"sync"
	"time"
)

func sign(key, payload string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(payload))
	return hex.EncodeToString(h.Sum(nil))
}

// A new double click creates a different, short-lived browser ticket. The
// long-lived process key never enters a URL, HTML, or browser storage.
func Ticket(key string) string {
	id := strconv.FormatInt(time.Now().Unix(), 10) + "." + rand.Text()
	return id + "." + sign(key, "ticket:"+id)
}
func Proof(key, challenge string) string { return sign(key, "instance:"+challenge) }

type sessions struct {
	mu   sync.Mutex
	root string
	used map[string]time.Time
	live map[string]time.Time
}

func (s *sessions) exchange(ticket string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, m := range []map[string]time.Time{s.used, s.live} {
		for k, until := range m {
			if now.After(until) {
				delete(m, k)
			}
		}
	}
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || len(s.used) >= 128 || len(s.live) >= 128 {
		return ""
	}
	ts, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || ts < now.Unix()-90 || ts > now.Unix()+2 || !s.used[ticket].IsZero() {
		return ""
	}
	if !hmac.Equal([]byte(parts[2]), []byte(sign(s.root, "ticket:"+parts[0]+"."+parts[1]))) {
		return ""
	}
	s.used[ticket] = now.Add(100 * time.Second)
	token := rand.Text() + rand.Text()
	s.live[token] = now.Add(12 * time.Hour)
	return token
}
func (s *sessions) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live[token].After(time.Now())
}
