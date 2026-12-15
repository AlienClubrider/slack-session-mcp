package creds

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/golang/snappy"
)

// firefoxCookie reads the slack.com d cookie from a Firefox profile. Firefox
// stores cookie values unencrypted in cookies.sqlite.
func firefoxCookie(profile string) (string, error) {
	rows, err := readSQLiteTable(filepath.Join(profile, "cookies.sqlite"), "moz_cookies",
		[]string{"name", "value", "host"}, []int{2, 3, 4})
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		name, _ := row[0].(string)
		value, _ := row[1].(string)
		host, _ := row[2].(string)
		if name == "d" && isSlackHost(host) && strings.HasPrefix(value, "xoxd-") {
			return value, nil
		}
	}
	return "", errors.New("no d cookie for slack.com")
}

// firefoxWorkspaces reads Slack's localConfig from Firefox's localStorage
// (storage/default/https+++app.slack.com/ls/data.sqlite).
func firefoxWorkspaces(profile string) ([]Workspace, error) {
	path := filepath.Join(profile, "storage", "default", "https+++app.slack.com", "ls", "data.sqlite")
	if !exists(path) {
		return nil, errors.New("not signed in to app.slack.com in this profile")
	}
	rows, err := readSQLiteTable(path, "data",
		[]string{"key", "conversion_type", "compression_type", "value"}, []int{0, 2, 3, 5})
	if err != nil {
		return nil, err
	}
	for _, want := range localConfigKeys {
		for _, row := range rows {
			if k, _ := row[0].(string); k != want {
				continue
			}
			value, err := firefoxValue(row[2], row[3])
			if err != nil {
				return nil, err
			}
			return parseLocalConfig(value)
		}
	}
	return nil, errors.New("not signed in to app.slack.com in this profile")
}

// firefoxValue undoes Firefox's storage of a localStorage value: optional
// snappy compression (compression_type 1), then UTF-8 or Latin-1 bytes. Older
// builds stored UTF-16, which is detected by its zero bytes.
func firefoxValue(compression, raw any) ([]byte, error) {
	var b []byte
	switch v := raw.(type) {
	case []byte:
		b = v
	case string:
		b = []byte(v)
	default:
		return nil, fmt.Errorf("unexpected localStorage value type %T", raw)
	}
	if isInt(compression, 1) {
		d, err := snappy.Decode(nil, b)
		if err != nil {
			return nil, fmt.Errorf("decompressing localStorage value: %w", err)
		}
		b = d
	}
	if len(b) >= 2 && b[1] == 0 && b[0] != 0 {
		b = utf16LE(b)
	}
	return b, nil
}

// isInt reports whether v (any integer type the SQLite reader returns) equals n.
func isInt(v any, n int64) bool {
	switch x := v.(type) {
	case int8:
		return int64(x) == n
	case int16:
		return int64(x) == n
	case int32:
		return int64(x) == n
	case int64:
		return x == n
	case int:
		return int64(x) == n
	case uint8:
		return int64(x) == n
	}
	return false
}
