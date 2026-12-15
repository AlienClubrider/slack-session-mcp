package creds

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang/snappy"
	"github.com/syndtr/goleveldb/leveldb"
)

const (
	fixturePassword = "fixture-safe-storage-password" // matches testdata/make_fixtures.py
	fixtureCookie   = "xoxd-FAKEcookieValue%2FforTests%3D"
)

// fakeMac builds a home folder with a Chrome profile (fixture cookies plus a
// generated localStorage LevelDB) and a Firefox profile.
func fakeMac(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	support := filepath.Join(home, "Library", "Application Support")
	chromeProfile := filepath.Join(support, "Google", "Chrome", "Default")
	copyTree(t, filepath.Join("testdata", "chromium", "Default"), chromeProfile)
	writeLocalStorage(t, filepath.Join(chromeProfile, "Local Storage", "leveldb"),
		`{"teams":{"T0CHROME":{"token":"xoxc-fake-chrome-token","name":"Acme","url":"https://acme.slack.com/"}}}`)
	copyTree(t, filepath.Join("testdata", "firefox"), filepath.Join(support, "Firefox", "Profiles"))
	return home
}

func writeLocalStorage(t *testing.T, dir, config string) {
	t.Helper()
	db, err := leveldb.OpenFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]byte("_https://app.slack.com\x00\x01localConfig_v2"), append([]byte{0x01}, config...), nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func resolver(home string, env map[string]string, keychainCalls *int) *Resolver {
	return &Resolver{
		Getenv: func(k string) string { return env[k] },
		Home:   home,
		GOOS:   "darwin",
		Keychain: func(service string) (string, error) {
			if keychainCalls != nil {
				*keychainCalls++
			}
			if service == "Chrome Safe Storage" {
				return fixturePassword, nil
			}
			return "", errors.New("not found")
		},
		Logf: func(string, ...any) {},
	}
}

func TestEnvTokenWinsOverBrowser(t *testing.T) {
	calls := 0
	r := resolver(fakeMac(t), map[string]string{"SLACK_TOKEN": "xoxc-env-token", "SLACK_COOKIE": "d=xoxd-env-cookie;"}, &calls)
	c, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "xoxc-env-token" || c.Cookie != "xoxd-env-cookie" || c.Source != "env" {
		t.Fatalf("got %+v", c)
	}
	if calls != 0 {
		t.Fatalf("browser Keychain was read %d times; env should win without touching it", calls)
	}
}

func TestEnvUserTokenNeedsNoCookie(t *testing.T) {
	r := resolver(t.TempDir(), map[string]string{"SLACK_TOKEN": "xoxp-user-token"}, nil)
	r.GOOS = "linux"
	c, err := r.Resolve(context.Background())
	if err != nil || c.Token != "xoxp-user-token" || c.Cookie != "" {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestEnvXoxcWithoutCookieTakesBrowserCookie(t *testing.T) {
	r := resolver(fakeMac(t), map[string]string{"SLACK_TOKEN": "xoxc-env-token", "SLACK_BROWSER": "chrome"}, nil)
	c, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "xoxc-env-token" || c.Cookie != fixtureCookie {
		t.Fatalf("got %+v", c)
	}
}

func TestEnvXoxcWithoutCookieOffMacFails(t *testing.T) {
	r := resolver(t.TempDir(), map[string]string{"SLACK_TOKEN": "xoxc-env-token"}, nil)
	r.GOOS = "linux"
	if _, err := r.Resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "SLACK_COOKIE") {
		t.Fatalf("want an error naming SLACK_COOKIE, got %v", err)
	}
}

func TestCookieWithoutTokenFails(t *testing.T) {
	r := resolver(t.TempDir(), map[string]string{"SLACK_COOKIE": "xoxd-x"}, nil)
	if _, err := r.Resolve(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestBadTokenPrefixFails(t *testing.T) {
	r := resolver(t.TempDir(), map[string]string{"SLACK_TOKEN": "abc"}, nil)
	if _, err := r.Resolve(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestNoEnvOffMacFails(t *testing.T) {
	r := resolver(t.TempDir(), map[string]string{}, nil)
	r.GOOS = "linux"
	_, err := r.Resolve(context.Background())
	if err == nil || !strings.Contains(err.Error(), "macOS") {
		t.Fatalf("got %v", err)
	}
}

func TestBrowserChromeFirst(t *testing.T) {
	r := resolver(fakeMac(t), map[string]string{}, nil)
	c, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.Source != "chrome" || c.Token != "xoxc-fake-chrome-token" || c.Cookie != fixtureCookie || c.Team != "Acme" {
		t.Fatalf("got %+v", c)
	}
}

func TestBrowserFirefoxWithTeamPick(t *testing.T) {
	r := resolver(fakeMac(t), map[string]string{"SLACK_BROWSER": "firefox", "SLACK_TEAM": "beta"}, nil)
	c, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.Source != "firefox" || c.Token != "xoxc-fake-firefox-token-2" || c.Cookie != fixtureCookie || c.Team != "Beta Corp" {
		t.Fatalf("got %+v", c)
	}
}

func TestBrowserUnknownTeamListsChoices(t *testing.T) {
	r := resolver(fakeMac(t), map[string]string{"SLACK_BROWSER": "firefox", "SLACK_TEAM": "nope"}, nil)
	_, err := r.Resolve(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Beta Corp (T0FAKE2)") {
		t.Fatalf("got %v", err)
	}
}

func TestBrowserFallsThroughWhenKeychainDenied(t *testing.T) {
	r := resolver(fakeMac(t), map[string]string{"SLACK_BROWSER": "chrome,firefox"}, nil)
	r.Keychain = func(string) (string, error) { return "", errors.New("denied") }
	c, err := r.Resolve(context.Background())
	if err != nil || c.Source != "firefox" {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestIslandOverrides(t *testing.T) {
	home := fakeMac(t)
	profile := filepath.Join(home, "Library", "Application Support", "Google", "Chrome", "Default")
	var asked []string
	r := resolver(home, map[string]string{
		"SLACK_BROWSER":             "island",
		"SLACK_BROWSER_PROFILE_DIR": profile,
		"SLACK_KEYCHAIN_SERVICE":    "Custom Safe Storage",
	}, nil)
	r.Keychain = func(s string) (string, error) { asked = append(asked, s); return fixturePassword, nil }
	c, err := r.Resolve(context.Background())
	if err != nil || c.Source != "island" || c.Cookie != fixtureCookie {
		t.Fatalf("got %+v, %v", c, err)
	}
	if len(asked) != 1 || asked[0] != "Custom Safe Storage" {
		t.Fatalf("keychain asked for %v", asked)
	}
}

func TestUnknownBrowserName(t *testing.T) {
	r := resolver(t.TempDir(), map[string]string{"SLACK_BROWSER": "netscape"}, nil)
	if _, err := r.Resolve(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestChromiumCookieFixtureDecrypt(t *testing.T) {
	got, err := chromiumCookie(filepath.Join("testdata", "chromium", "Default"), fixturePassword)
	if err != nil || got != fixtureCookie {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := chromiumCookie(filepath.Join("testdata", "chromium", "Default"), "wrong-password"); err == nil {
		t.Fatal("wrong password should not yield a cookie")
	}
}

func TestDecryptChromeCookieRoundTrip(t *testing.T) {
	for _, plain := range []string{"xoxd-short", strings.Repeat("h", 32) + "xoxd-with-host-hash"} {
		enc := chromeEncrypt(t, "pw", []byte(plain))
		got, err := decryptChromeCookie(enc, "pw")
		if err != nil || !strings.HasPrefix(got, "xoxd-") || !strings.HasSuffix(plain, got) {
			t.Fatalf("plain %q: got %q, %v", plain, got, err)
		}
	}
	if _, err := decryptChromeCookie([]byte("v99abcdefghijklmnop"), "pw"); err == nil {
		t.Fatal("unknown prefix should fail")
	}
}

func chromeEncrypt(t *testing.T, password string, plain []byte) []byte {
	t.Helper()
	key, _ := pbkdf2.Key(sha1.New, password, []byte("saltysalt"), 1003, 16)
	block, _ := aes.NewCipher(key)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	for i := 0; i < pad; i++ {
		plain = append(plain, byte(pad))
	}
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, []byte("                ")).CryptBlocks(out, plain)
	return append([]byte("v10"), out...)
}

func TestFirefoxCookieNeedsWAL(t *testing.T) {
	profile := filepath.Join("testdata", "firefox", "abcd1234.default-release")
	got, err := firefoxCookie(profile)
	if err != nil || got != fixtureCookie {
		t.Fatalf("with WAL: got %q, %v", got, err)
	}
	// Without the -wal file the Slack row is not in the database: proves the
	// WAL pages are what carry it.
	dir := t.TempDir()
	copyTree(t, profile, dir)
	if err := os.Remove(filepath.Join(dir, "cookies.sqlite-wal")); err != nil {
		t.Fatal(err)
	}
	if got, err := firefoxCookie(dir); err == nil {
		t.Fatalf("without WAL expected no cookie, got %q", got)
	}
}

func TestFirefoxValueSnappyAndUTF16(t *testing.T) {
	cfg := []byte(`{"teams":{}}`)
	got, err := firefoxValue(int64(1), snappy.Encode(nil, cfg))
	if err != nil || string(got) != string(cfg) {
		t.Fatalf("snappy: %q %v", got, err)
	}
	var u16 []byte
	for _, c := range cfg {
		u16 = append(u16, c, 0)
	}
	got, err = firefoxValue(int64(0), u16)
	if err != nil || string(got) != string(cfg) {
		t.Fatalf("utf16: %q %v", got, err)
	}
}

func TestChromiumUTF16LocalStorage(t *testing.T) {
	v := []byte{0x00}
	for _, c := range `{"a":1}` {
		v = append(v, byte(c), 0)
	}
	if got := string(decodeChromiumString(v)); got != `{"a":1}` {
		t.Fatalf("got %q", got)
	}
}

func TestKeychainCached(t *testing.T) {
	n := 0
	k := cachedKeychain(func(string) (string, error) { n++; return "pw", nil })
	_, _ = k("A")
	_, _ = k("A")
	if n != 1 {
		t.Fatalf("read %d times", n)
	}
}
