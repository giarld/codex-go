//go:build cgo

package secure

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#cgo codexgo_testkeychain CFLAGS: -DCODEX_GO_TEST_KEYCHAIN
#include <Security/Security.h>

#ifdef CODEX_GO_TEST_KEYCHAIN
#include "testdata/keychain.h"
#else
static OSStatus keychainItem(CFMutableDictionaryRef query, CFTypeRef *result) {
	return result ? SecItemCopyMatching(query, result) : SecItemAdd(query, NULL);
}
#endif

// One wrapping key per user. Neither API keys nor instance tokens appear
// in Keychain attributes, command arguments or environment variables.
static OSStatus masterKey(unsigned char *key, int add) {
	CFMutableDictionaryRef query = CFDictionaryCreateMutable(NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
	CFDictionarySetValue(query, kSecAttrService, CFSTR("codex-go"));
	CFDictionarySetValue(query, kSecAttrAccount, CFSTR("local-encryption-v1"));
	OSStatus status;
	if (add) {
		CFDataRef data = CFDataCreate(NULL, key, 32);
		CFDictionarySetValue(query, kSecValueData, data);
		status = keychainItem(query, NULL);
		CFRelease(data);
	} else {
		CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
		CFTypeRef result = NULL;
		status = keychainItem(query, &result);
		if (status == errSecSuccess) {
			if (result && CFGetTypeID(result) == CFDataGetTypeID() && CFDataGetLength(result) == 32) {
				CFDataGetBytes(result, CFRangeMake(0, 32), key);
			} else {
				status = errSecDecode;
			}
		}
		if (result) CFRelease(result);
	}
	CFRelease(query);
	return status;
}
*/
import "C"

import (
	"crypto/rand"
	"fmt"
)

func keychainKey(create bool) ([]byte, error) {
	key := make([]byte, 32)
	ptr := (*C.uchar)(&key[0])
	status := C.masterKey(ptr, 0)
	if status == C.errSecItemNotFound && create {
		rand.Read(key)
		status = C.masterKey(ptr, 1)
		if status == C.errSecDuplicateItem {
			// A simultaneous first launch installed the key first.
			status = C.masterKey(ptr, 0)
		}
	}
	if status != C.errSecSuccess {
		clear(key)
		return nil, fmt.Errorf("无法访问 macOS 钥匙串中的 codex-go 密钥（%d），请检查登录钥匙串和访问权限", status)
	}
	return key, nil
}
