package creds

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// browser is one place Slack session data can live.
type browser struct {
	name string // the value SLACK_BROWSER takes
	// chromium browsers: data folders under ~/Library/Application Support
	// (first that exists wins) and Keychain "Safe Storage" service names.
	dataDirs  []string
	keychain  []string
	noProfile bool // the data folder is itself the profile (Slack desktop app)
	firefox   bool
}

// knownBrowsers lists the supported browsers in the order they are tried.
//
// Island (the enterprise Chromium browser) is not documented publicly. Its
// folder and Keychain names below follow Chromium's convention of using the
// product name; they are a best guess. If they differ on your Mac, set
// SLACK_BROWSER_PROFILE_DIR and SLACK_KEYCHAIN_SERVICE.
var knownBrowsers = []browser{
	{name: "chrome", dataDirs: []string{"Google/Chrome"}, keychain: []string{"Chrome Safe Storage"}},
	{name: "brave", dataDirs: []string{"BraveSoftware/Brave-Browser"}, keychain: []string{"Brave Safe Storage"}},
	{name: "island", dataDirs: []string{"Island", "Island Browser", "Island/Island"}, keychain: []string{"Island Safe Storage", "Island Browser Safe Storage"}},
	{name: "firefox", dataDirs: []string{"Firefox/Profiles"}, firefox: true},
	{name: "slack", dataDirs: []string{"Slack"}, keychain: []string{"Slack Safe Storage"}, noProfile: true},
}

// selectedBrowsers applies SLACK_BROWSER (one name or a comma list) and
// SLACK_KEYCHAIN_SERVICE.
func (r *Resolver) selectedBrowsers() ([]browser, error) {
	want := strings.ToLower(strings.TrimSpace(r.Getenv("SLACK_BROWSER")))
	var out []browser
	if want == "" {
		out = append(out, knownBrowsers...)
	} else {
		for _, name := range strings.Split(want, ",") {
			name = strings.TrimSpace(name)
			found := false
			for _, b := range knownBrowsers {
				if b.name == name {
					out = append(out, b)
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("SLACK_BROWSER %q is not one of chrome, brave, island, firefox, slack", name)
			}
		}
	}
	if svc := strings.TrimSpace(r.Getenv("SLACK_KEYCHAIN_SERVICE")); svc != "" {
		for i := range out {
			if !out[i].firefox {
				out[i].keychain = []string{svc}
			}
		}
	}
	return out, nil
}

// profiles lists profile folders for a browser. SLACK_BROWSER_PROFILE_DIR
// overrides discovery: it may be a single profile or a browser's data folder.
func (r *Resolver) profiles(b browser) []string {
	if dir := strings.TrimSpace(r.Getenv("SLACK_BROWSER_PROFILE_DIR")); dir != "" {
		dir = expandHome(dir, r.Home)
		if b.firefox {
			if exists(filepath.Join(dir, "cookies.sqlite")) {
				return []string{dir}
			}
			return subdirsWith(dir, "cookies.sqlite")
		}
		if isChromiumProfile(dir) {
			return []string{dir}
		}
		return chromiumProfiles(dir)
	}
	for _, rel := range b.dataDirs {
		base := r.appSupport(rel)
		if !exists(base) {
			continue
		}
		switch {
		case b.firefox:
			return subdirsWith(base, "cookies.sqlite")
		case b.noProfile:
			return []string{base}
		default:
			if p := chromiumProfiles(base); len(p) > 0 {
				return p
			}
		}
	}
	return nil
}

func (b browser) workspaces(r *Resolver, profile string) ([]Workspace, error) {
	if b.firefox {
		return firefoxWorkspaces(profile)
	}
	return chromiumWorkspaces(profile)
}

func (b browser) cookie(r *Resolver, profile string) (string, error) {
	if b.firefox {
		return firefoxCookie(profile)
	}
	var lastErr error
	for _, svc := range b.keychain {
		password, err := r.Keychain(svc)
		if err != nil {
			lastErr = err
			continue
		}
		return chromiumCookie(profile, password)
	}
	return "", lastErr
}

func isChromiumProfile(dir string) bool {
	return exists(filepath.Join(dir, "Local Storage")) || exists(filepath.Join(dir, "Cookies")) || exists(filepath.Join(dir, "Network", "Cookies"))
}

func chromiumProfiles(base string) []string {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && (e.Name() == "Default" || strings.HasPrefix(e.Name(), "Profile ")) {
			out = append(out, filepath.Join(base, e.Name()))
		}
	}
	sort.Strings(out) // "Default" sorts before "Profile N"
	return out
}

func subdirsWith(base, file string) []string {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && exists(filepath.Join(base, e.Name(), file)) {
			out = append(out, filepath.Join(base, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
