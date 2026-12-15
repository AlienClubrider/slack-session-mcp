package creds

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

// macKeychain reads a browser's "Safe Storage" password from the macOS
// login Keychain. macOS asks once whether to allow it.
func macKeychain(service string) (string, error) {
	out, err := exec.Command("security", "find-generic-password", "-s", service, "-w").Output() // #nosec G204 -- service is a fixed browser name or the user's own setting
	if err != nil {
		return "", fmt.Errorf("could not read %q from the Keychain (not found, or access denied)", service)
	}
	return strings.TrimSpace(string(out)), nil
}

// cachedKeychain remembers passwords in memory for the life of the process,
// so a re-read after an auth error does not prompt again.
func cachedKeychain(read func(string) (string, error)) func(string) (string, error) {
	var mu sync.Mutex
	cache := map[string]string{}
	return func(service string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if v, ok := cache[service]; ok {
			return v, nil
		}
		v, err := read(service)
		if err == nil {
			cache[service] = v
		}
		return v, err
	}
}
