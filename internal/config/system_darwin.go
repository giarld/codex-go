//go:build cgo

package config

/*
#cgo LDFLAGS: -framework CoreFoundation -framework CFNetwork
#include <CFNetwork/CFNetwork.h>
#include <stdlib.h>
#include <string.h>

// Ask CFNetwork to apply the user's exclusions. Inspect the first choice
// only. Never fetch or execute a PAC or skip past it to another proxy.
static int localProxy(CFURLRef url, CFDictionaryRef settings, int *socks) {
	CFArrayRef choices = CFNetworkCopyProxiesForURL(url, settings);
	if (!choices) return 0;
	int port = 0;
	if (CFArrayGetCount(choices)) {
		CFDictionaryRef proxy = CFArrayGetValueAtIndex(choices, 0);
		CFStringRef kind = CFDictionaryGetValue(proxy, kCFProxyTypeKey);
		CFStringRef host = CFDictionaryGetValue(proxy, kCFProxyHostNameKey);
		CFNumberRef number = CFDictionaryGetValue(proxy, kCFProxyPortNumberKey);
		if (kind && host && number && CFGetTypeID(host) == CFStringGetTypeID()
			&& CFGetTypeID(number) == CFNumberGetTypeID()
			&& !CFDictionaryContainsKey(proxy, kCFProxyUsernameKey)
			&& !CFDictionaryContainsKey(proxy, kCFProxyPasswordKey)
			&& (CFEqual(host, CFSTR("127.0.0.1")) ||
				CFStringCompare(host, CFSTR("localhost"), kCFCompareCaseInsensitive) == kCFCompareEqualTo)) {
			*socks = CFEqual(kind, kCFProxyTypeSOCKS);
			if (*socks || CFEqual(kind, kCFProxyTypeHTTPS)) {
				if (!CFNumberGetValue(number, kCFNumberIntType, &port)) port = 0;
			}
		}
	}
	CFRelease(choices);
	return port;
}

static int currentProxy(const char *target, int *socks) {
	CFURLRef url = CFURLCreateWithBytes(NULL, (const UInt8 *)target, strlen(target), kCFStringEncodingUTF8, NULL);
	if (!url) return 0;
	CFDictionaryRef settings = CFNetworkCopySystemProxySettings();
	int port = 0;
	if (settings) {
		port = localProxy(url, settings, socks);
		CFRelease(settings);
	}
	CFRelease(url);
	return port;
}
*/
import "C"

import (
	"net"
	"net/url"
	"strconv"
	"unsafe"
)

func SystemProxy(host string, port int) *url.URL {
	target := C.CString("https://" + net.JoinHostPort(host, "443") + "/")
	defer C.free(unsafe.Pointer(target))
	var socks C.int
	n := int(C.currentProxy(target, &socks))
	if n == 0 {
		return nil
	}
	scheme := "http"
	if socks != 0 {
		scheme = "socks5"
	}
	return parseSystemProxy(scheme+"://127.0.0.1:"+strconv.Itoa(n), port)
}
