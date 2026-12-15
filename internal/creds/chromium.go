package creds

// Chromium reading is adapted from Switchboard's integrations/slack/tokens.go
// (Elastic License 2.0). Changes: LevelDB and SQLite are loaded into memory
// instead of copied to a temp folder, the Network/Cookies path and UTF-16
// localStorage values are handled, and the stdlib pbkdf2 is used.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
)

// slackLocalConfig is the part of Slack's localConfig_vN we need.
type slackLocalConfig struct {
	Teams map[string]struct {
		Token string `json:"token"`
		Name  string `json:"name"`
		URL   string `json:"url"`
	} `json:"teams"`
}

var localConfigKeys = []string{"localConfig_v2", "localConfig_v3", "localConfig_v4", "localConfig_v5"}

// chromiumWorkspaces reads Slack's localConfig from a Chromium profile's
// localStorage LevelDB.
func chromiumWorkspaces(profile string) ([]Workspace, error) {
	dir := filepath.Join(profile, "Local Storage", "leveldb")
	db, err := openLevelDBInMemory(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	for _, k := range localConfigKeys {
		val, err := db.Get([]byte("_https://app.slack.com\x00\x01"+k), nil)
		if err != nil {
			continue
		}
		return parseLocalConfig(decodeChromiumString(val))
	}
	return nil, errors.New("not signed in to app.slack.com in this profile")
}

// decodeChromiumString decodes a localStorage value: a 0x01 prefix means
// Latin-1 bytes, 0x00 means UTF-16LE.
func decodeChromiumString(v []byte) []byte {
	if len(v) == 0 {
		return v
	}
	switch v[0] {
	case 0x01:
		return v[1:]
	case 0x00:
		return utf16LE(v[1:])
	}
	return v
}

func utf16LE(b []byte) []byte {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return []byte(string(utf16.Decode(u)))
}

func parseLocalConfig(data []byte) ([]Workspace, error) {
	var cfg slackLocalConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("reading Slack localConfig: %w", err)
	}
	out := make([]Workspace, 0, len(cfg.Teams))
	for id, t := range cfg.Teams {
		name := t.Name
		if name == "" {
			name = id
		}
		out = append(out, Workspace{ID: id, Name: name, URL: t.URL, Token: t.Token})
	}
	return out, nil
}

var ldbName = regexp.MustCompile(`^(?:(\d+)\.(ldb|sst|log)|MANIFEST-(\d+))$`)

// openLevelDBInMemory loads a LevelDB folder into memory and opens it
// read-only, so the browser's lock is not touched and nothing is copied to
// disk.
func openLevelDBInMemory(dir string) (*leveldb.DB, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("no localStorage at %s", dir)
	}
	stor := storage.NewMemStorage()
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if e.Name() == "CURRENT" {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			m := ldbName.FindStringSubmatch(strings.TrimSpace(string(data)))
			if m == nil || m[3] == "" {
				return nil, errors.New("unreadable LevelDB CURRENT file")
			}
			n, _ := strconv.ParseInt(m[3], 10, 64)
			if err := stor.SetMeta(storage.FileDesc{Type: storage.TypeManifest, Num: n}); err != nil {
				return nil, err
			}
			continue
		}
		m := ldbName.FindStringSubmatch(e.Name())
		if m == nil {
			continue // LOCK, LOG, LOG.old
		}
		var fd storage.FileDesc
		if m[3] != "" {
			n, _ := strconv.ParseInt(m[3], 10, 64)
			fd = storage.FileDesc{Type: storage.TypeManifest, Num: n}
		} else {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			fd = storage.FileDesc{Type: storage.TypeTable, Num: n}
			if m[2] == "log" {
				fd.Type = storage.TypeJournal
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue // a file the browser just removed
		}
		w, err := stor.Create(fd)
		if err != nil {
			return nil, err
		}
		_, werr := w.Write(data)
		cerr := w.Close()
		if werr != nil || cerr != nil {
			return nil, errors.Join(werr, cerr)
		}
	}
	db, err := leveldb.Open(stor, &opt.Options{ReadOnly: true, Strict: opt.NoStrict})
	if err != nil {
		return nil, fmt.Errorf("opening localStorage: %w", err)
	}
	return db, nil
}

// chromiumCookie reads and decrypts the slack.com d cookie from a Chromium
// profile's Cookies database.
func chromiumCookie(profile, password string) (string, error) {
	var path string
	for _, p := range []string{filepath.Join(profile, "Network", "Cookies"), filepath.Join(profile, "Cookies")} {
		if exists(p) {
			path = p
			break
		}
	}
	if path == "" {
		return "", errors.New("no Cookies database")
	}
	rows, err := readSQLiteTable(path, "cookies", []string{"host_key", "name", "value", "encrypted_value"},
		// Positions in Chrome's current schema, used if the schema can't be parsed.
		[]int{1, 3, 4, 5})
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		host, _ := row[0].(string)
		name, _ := row[1].(string)
		if name != "d" || !isSlackHost(host) {
			continue
		}
		if v, _ := row[2].(string); strings.HasPrefix(v, "xoxd-") {
			return v, nil
		}
		enc, _ := row[3].([]byte)
		if len(enc) == 0 {
			continue
		}
		v, err := decryptChromeCookie(enc, password)
		if err == nil && strings.HasPrefix(v, "xoxd-") {
			return v, nil
		}
	}
	return "", errors.New("no d cookie for slack.com (or it could not be decrypted)")
}

func isSlackHost(h string) bool {
	return h == "slack.com" || h == ".slack.com" || strings.HasSuffix(h, ".slack.com")
}

// decryptChromeCookie decrypts a macOS Chromium encrypted_value: "v10"/"v11"
// prefix, AES-128-CBC, key = PBKDF2-SHA1(password, "saltysalt", 1003, 16),
// IV of 16 spaces. Newer Chromium prepends a 32-byte hash of the host to the
// plaintext, so the value is found by its xoxd- prefix.
func decryptChromeCookie(encrypted []byte, password string) (string, error) {
	if len(encrypted) <= 3 {
		return "", errors.New("too short")
	}
	prefix := string(encrypted[:3])
	if prefix != "v10" && prefix != "v11" {
		return "", fmt.Errorf("unknown prefix %q", prefix)
	}
	encrypted = encrypted[3:]
	if len(encrypted) == 0 || len(encrypted)%aes.BlockSize != 0 {
		return "", errors.New("not block-aligned")
	}
	key, err := pbkdf2.Key(sha1.New, password, []byte("saltysalt"), 1003, 16)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	iv := []byte("                ")
	out := make([]byte, len(encrypted))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, encrypted)
	pad := int(out[len(out)-1])
	if pad < 1 || pad > aes.BlockSize {
		return "", errors.New("bad padding (wrong Keychain password?)")
	}
	out = out[:len(out)-pad]
	s := string(out)
	if i := strings.Index(s, "xoxd-"); i >= 0 {
		return s[i:], nil
	}
	return s, nil
}
