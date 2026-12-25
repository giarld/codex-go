package config

import (
	"net/url"

	"golang.org/x/sys/windows/registry"
)

// SystemProxy only reads a static proxy explicitly enabled for the current
// Windows user. No probing local ports, configuration writes or PAC execution.
func SystemProxy(host string, port int) *url.URL {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enabled != 1 {
		return nil
	}
	exclusions, _, _ := k.GetStringValue("ProxyOverride")
	if bypassProxy(host, exclusions) {
		return nil
	}
	value, _, err := k.GetStringValue("ProxyServer")
	if err != nil {
		return nil
	}
	return parseSystemProxy(value, port)
}
