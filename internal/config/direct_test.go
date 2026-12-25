package config

import "testing"

func TestOfficialHostsReserved(t *testing.T) {
	for _, url := range []string{"https://api.openai.com/v1", "https://chatgpt.com/backend-api/codex", "https://CHATGPT.COM.:443", "https://subdomain.chatgpt.com"} {
		if validateURL(Provider{BaseURL: url}) == nil {
			t.Error("accepted official host", url)
		}
	}
}
