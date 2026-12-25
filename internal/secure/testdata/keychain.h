// Only the -tags codexgo_testkeychain build uses a private, temporary
// file-based Keychain. Never fall back to the user's search list on error.
#include <stdio.h>
#include <stdlib.h>
#include <limits.h>
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
static OSStatus testKeychain(SecKeychainRef *chain) {
	const char *dir = getenv("CODEX_GO_HOME");
	char path[PATH_MAX];
	if (!dir || dir[0] != '/' ||
		snprintf(path, sizeof(path), "%s/synthetic.keychain", dir) >= sizeof(path)) return errSecParam;
	SecKeychainSetUserInteractionAllowed(false);
	const char pass[] = "synthetic-test-only";
	OSStatus status = SecKeychainCreate(path, sizeof(pass)-1, pass, false, NULL, chain);
	if (status == errSecDuplicateKeychain) {
		status = SecKeychainOpen(path, chain);
		if (status == errSecSuccess)
			status = SecKeychainUnlock(*chain, sizeof(pass)-1, pass, true);
	}
	return status;
}
#pragma clang diagnostic pop

static OSStatus keychainItem(CFMutableDictionaryRef query, CFTypeRef *result) {
	SecKeychainRef chain = NULL;
	OSStatus status = testKeychain(&chain);
	if (status == errSecSuccess) {
		if (result) {
			CFArrayRef list = CFArrayCreate(NULL, (const void **)&chain, 1, &kCFTypeArrayCallBacks);
			CFDictionarySetValue(query, kSecMatchSearchList, list);
			CFRelease(list);
			status = SecItemCopyMatching(query, result);
		} else {
			CFDictionarySetValue(query, kSecUseKeychain, chain);
			status = SecItemAdd(query, NULL);
		}
	}
	if (chain) CFRelease(chain);
	return status;
}
