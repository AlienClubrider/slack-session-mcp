// Package setuppage serves the small local page where the user pastes their
// Slack token and cookie. It listens on 127.0.0.1 only, behind a one-time key
// in the URL, and stops after a successful save or after a time limit.
package setuppage

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/AlienClubrider/slack-session-mcp/internal/session"
)

//go:embed page.html
var pageHTML string

var pageTmpl = template.Must(template.New("page").Parse(pageHTML))

// Pages starts setup pages. Only one runs at a time; asking again while one
// is open returns the same address.
type Pages struct {
	Check   func(context.Context, session.Session) (session.Identity, error)
	Save    func(session.Session) error
	Saved   func()             // called after a save, e.g. to drop a cached client
	Open    func(string) error // opens a URL in the user's browser
	Timeout time.Duration      // how long a page stays open; default 10 minutes

	mu      sync.Mutex
	current *page
}

type page struct {
	url  string
	key  string
	host string
	srv  *http.Server
	once sync.Once
	done chan struct{}
}

// Result is what starting a page gives back.
type Result struct {
	URL    string
	Opened bool // false when the browser could not be opened automatically
}

// Start serves a setup page (or reuses the open one) and tries to open it.
func (p *Pages) Start() (Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil {
		pg, err := p.serve()
		if err != nil {
			return Result{}, err
		}
		p.current = pg
	}
	opened := p.Open != nil && p.Open(p.current.url) == nil
	return Result{URL: p.current.url, Opened: opened}, nil
}

func (p *Pages) serve() (*page, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		ln.Close()
		return nil, err
	}
	pg := &page{key: hex.EncodeToString(b), host: ln.Addr().String(), done: make(chan struct{})}
	pg.url = "http://" + pg.host + "/" + pg.key
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { p.handle(pg, w, r) })
	pg.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = pg.srv.Serve(ln) }()

	timeout := p.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	go func() {
		select {
		case <-time.After(timeout):
		case <-pg.done:
			time.Sleep(time.Second) // let the success answer reach the page
		}
		p.stop(pg)
	}()
	return pg, nil
}

func (p *Pages) stop(pg *page) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = pg.srv.Shutdown(ctx)
	p.mu.Lock()
	if p.current == pg {
		p.current = nil
	}
	p.mu.Unlock()
}

func (p *Pages) handle(pg *page, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	// Only the exact local address: blocks DNS-rebinding pages from reaching us.
	if r.Host != pg.host {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/"+pg.key:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; form-action 'none'; base-uri 'none'")
		_ = pageTmpl.Execute(w, map[string]string{"SaveURL": "/" + pg.key + "/save"})
	case r.Method == http.MethodPost && r.URL.Path == "/"+pg.key+"/save":
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+pg.host {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		p.save(pg, w, r)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (p *Pages) save(pg *page, w http.ResponseWriter, r *http.Request) {
	reply := func(code int, v map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	var in struct{ Token, Cookie, UC string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		reply(http.StatusBadRequest, map[string]any{"ok": false, "error": "Couldn't read the form. Reload the page and try again."})
		return
	}
	token, cookie := session.Normalize(in.Token, in.Cookie)
	uc := session.NormalizeUC(in.UC)
	if err := session.Validate(token, cookie); err != nil {
		reply(http.StatusBadRequest, map[string]any{"ok": false, "error": capitalize(err.Error()) + "."})
		return
	}
	if err := session.ValidateUC(uc); err != nil {
		reply(http.StatusBadRequest, map[string]any{"ok": false, "error": capitalize(err.Error()) + "."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	id, err := p.Check(ctx, session.Session{Token: token, Cookie: cookie, UC: uc})
	if errors.Is(err, session.ErrExpired) {
		reply(http.StatusBadRequest, map[string]any{"ok": false, "error": "Slack didn't accept that token and cookie. Copy both again from the same signed-in Slack tab."})
		return
	}
	if err != nil {
		msg := "Couldn't check with Slack: " + err.Error() + "."
		if session.IsDBSCError(err.Error()) {
			msg = "This browser locks Slack's cookie to this device (DBSC), so the d cookie alone is refused. " +
				"Sign in to Slack in Firefox or Safari (or the Slack desktop app), then copy both the token and the d cookie from that same browser or app. The page below shows how."
		}
		reply(http.StatusBadGateway, map[string]any{"ok": false, "error": msg})
		return
	}
	sess := session.Session{Token: token, Cookie: cookie, UC: uc, Team: id.Team, TeamID: id.TeamID, User: id.User, UserID: id.UserID, URL: id.URL}
	if err := p.Save(sess); err != nil {
		reply(http.StatusInternalServerError, map[string]any{"ok": false, "error": "Connected, but couldn't save the session on this computer."})
		return
	}
	if p.Saved != nil {
		p.Saved()
	}
	reply(http.StatusOK, map[string]any{"ok": true, "team": id.Team, "user": id.User})
	pg.once.Do(func() { close(pg.done) })
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// OpenInBrowser opens url with the system's default browser.
func OpenInBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
