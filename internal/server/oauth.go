package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// OAuth configures login through an OAuth2/OIDC provider (Hack Club's identity
// provider in production). Accounts are keyed by the provider's stable subject id.
type OAuth struct {
	ClientID     string
	ClientSecret string
	AuthorizeURL string
	TokenURL     string
	UserInfoURL  string
	RedirectURL  string // https://<host>/auth/callback
	Scope        string // default below; never "profile", which shares the legal name
	HTTP         *http.Client
}

const stateCookie = "vt_oauth_state"

func (s *Server) oauthStart(w http.ResponseWriter, r *http.Request) {
	o := s.OAuth
	if o == nil {
		fail(w, 404, "login not configured")
		return
	}
	var b [16]byte
	rand.Read(b[:])
	state := hex.EncodeToString(b[:])
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: "/auth", HttpOnly: true, Secure: strings.HasPrefix(o.RedirectURL, "https://"),
		SameSite: http.SameSiteLaxMode, MaxAge: 600})
	scope := o.Scope
	if scope == "" {
		// No "profile": we don't want anyone's name. All of these are allowed for Hack Club Auth community apps.
		scope = "openid email slack_id verification_status"
	}
	q := url.Values{"response_type": {"code"}, "client_id": {o.ClientID}, "redirect_uri": {o.RedirectURL}, "scope": {scope}, "state": {state}}
	http.Redirect(w, r, o.AuthorizeURL+"?"+q.Encode(), http.StatusFound)
}

var nonHandle = regexp.MustCompile(`[^a-z0-9_-]+`)

// handleFrom derives a valid, unused handle from the provider's username, never a real name.
// Without one (Hack Club Auth sends none) it is "user", "user-2", and so on.
func (s *Server) handleFrom(name string) string {
	h := strings.Trim(nonHandle.ReplaceAllString(strings.ToLower(name), "-"), "-_")
	if len(h) > 24 {
		h = h[:24]
	}
	if len(h) < 2 {
		h = "user"
	}
	for i := 0; ; i++ {
		c := h
		if i > 0 {
			c = fmt.Sprintf("%s-%d", h, i+1)
		}
		if _, taken := s.lookup(c); !taken {
			return c
		}
	}
}

// createOAuthUser inserts a first-login account. Two first logins can derive the same free
// handle at once; the loser of the insert retries with the next suffix. If the same
// provider account won a concurrent first login, it rotates that account's token instead.
func (s *Server) createOAuthUser(name, sub, tokenSHA string) (string, error) {
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		handle := s.handleFrom(name)
		if s.beforeOAuthInsert != nil {
			s.beforeOAuthInsert(handle)
		}
		_, err = s.DB.Exec(`INSERT INTO users(handle, token_sha, created, oauth_sub) VALUES(?,?,?,?)`, handle, tokenSHA, s.Now().Unix(), sub)
		if err == nil {
			return handle, nil
		}
		var existing string
		if s.DB.QueryRow(`SELECT handle FROM users WHERE oauth_sub = ?`, sub).Scan(&existing) == nil {
			if _, err := s.DB.Exec(`UPDATE users SET token_sha = ? WHERE oauth_sub = ?`, tokenSHA, sub); err != nil {
				return "", err
			}
			return existing, nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "unique") {
			return "", err
		}
	}
	return "", err
}

// CheckPublicURL validates -public-url for provider login: it must be an absolute https URL
// (http is allowed for localhost during development), since the OAuth redirect and the
// login page's server address are built from it.
func CheckPublicURL(raw string) error {
	if raw == "" {
		return errors.New("-public-url is required when login is enabled (OAUTH_CLIENT_ID is set), e.g. -public-url https://vibetime.example")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("-public-url %q must be an absolute URL like https://vibetime.example", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("-public-url %q must use https (http is only allowed for localhost)", raw)
}

const pageHead = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>vibetime login</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:640px;margin:40px auto;padding:0 16px;background:#fbfaf7;color:#1d1b18}
a{color:inherit}@media (prefers-color-scheme:dark){body{background:#151412;color:#ece8e1}}
.box{display:flex;flex-wrap:wrap;align-items:flex-start;gap:12px;padding:12px;border:1px solid #8884;border-radius:8px}
.box code{flex:1 1 280px;min-width:0;font-size:14px;line-height:1.7;overflow-wrap:anywhere}
.g{display:inline-block;max-width:100%}.f{white-space:nowrap}
button{margin-left:auto;font:inherit;font-size:14px;min-width:84px;padding:6px 12px;border:1px solid #8888;border-radius:6px;background:transparent;color:inherit;cursor:pointer}
button:hover,button:focus-visible{background:#8882}</style></head><body>`

var tokenPage = template.Must(template.New("t").Parse(pageHead + `<h1>Signed in as {{.Handle}}</h1>
<p>Copy this and paste it where <code>vibetime init</code> is waiting in your terminal, or run it on its own.</p>
<div class="box"><code id="cmd"><span class="g"><span class="f">vibetime login</span></span> <span class="g"><span class="f">-server</span> {{.Server}}</span> <span class="g"><span class="f">-token</span> {{.Token}}</span></code><button type="button" id="copy" aria-live="polite">Copy</button></div>
<p>For another computer, run the same command there. Keep it private: signing in again makes a new token and turns this one off.</p>
<p><a href="{{.Server}}/u/{{.Handle}}">Your public profile</a></p>
<script>
const b=document.getElementById("copy"),c=document.getElementById("cmd");let t;
b.onclick=async()=>{try{await navigator.clipboard.writeText(c.textContent);b.textContent="Copied"}
catch{const r=document.createRange();r.selectNodeContents(c);getSelection().removeAllRanges();getSelection().addRange(r);b.textContent="Selected, now copy"}
clearTimeout(t);t=setTimeout(()=>b.textContent="Copy",2000)};
</script></body></html>`))

var errorPage = template.Must(template.New("e").Parse(pageHead + `<h1>Not signed in</h1><p>{{.Message}}</p>
<p><a href="{{.Server}}/auth/login">Try again</a></p></body></html>`))

// server is the public base URL the redirect URL sits under.
func (o *OAuth) server() string {
	return strings.TrimSuffix(strings.TrimSuffix(o.RedirectURL, "/auth/callback"), "/")
}

// signInFailed answers a browser, so it explains and offers a retry instead of sending JSON.
func signInFailed(w http.ResponseWriter, o *OAuth, code int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	errorPage.Execute(w, map[string]string{"Message": message, "Server": o.server()})
}

func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	o := s.OAuth
	if o == nil {
		fail(w, 404, "login not configured")
		return
	}
	c, err := r.Cookie(stateCookie)
	if err != nil || c.Value == "" || c.Value != r.URL.Query().Get("state") {
		signInFailed(w, o, 400, "That sign-in expired.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/auth", MaxAge: -1})
	code := r.URL.Query().Get("code")
	if code == "" {
		signInFailed(w, o, 400, "Sign-in was cancelled.")
		return
	}
	hc := o.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {o.RedirectURL},
		"client_id": {o.ClientID}, "client_secret": {o.ClientSecret}}
	tr, err := hc.PostForm(o.TokenURL, form)
	if err != nil {
		signInFailed(w, o, 502, "Hack Club didn't finish signing you in.")
		return
	}
	defer tr.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if tr.StatusCode != 200 || json.NewDecoder(tr.Body).Decode(&tok) != nil || tok.AccessToken == "" {
		signInFailed(w, o, 502, "Hack Club didn't finish signing you in.")
		return
	}
	req, _ := http.NewRequest("GET", o.UserInfoURL, nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	ur, err := hc.Do(req)
	if err != nil {
		signInFailed(w, o, 502, "Hack Club didn't finish signing you in.")
		return
	}
	defer ur.Body.Close()
	var info struct {
		Sub               string `json:"sub"`
		PreferredUsername string `json:"preferred_username"`
		Email             string `json:"email"`
		SlackID           string `json:"slack_id"`
		Verification      string `json:"verification_status"`
		YSWSEligible      *bool  `json:"ysws_eligible"`
	}
	if ur.StatusCode != 200 || json.NewDecoder(ur.Body).Decode(&info) != nil || info.Sub == "" {
		signInFailed(w, o, 502, "Hack Club didn't finish signing you in.")
		return
	}
	var b [24]byte
	rand.Read(b[:])
	apiTok := "vt_" + hex.EncodeToString(b[:])
	var handle string
	if err := s.DB.QueryRow(`SELECT handle FROM users WHERE oauth_sub = ?`, info.Sub).Scan(&handle); err == nil {
		s.DB.Exec(`UPDATE users SET token_sha = ? WHERE oauth_sub = ?`, sha(apiTok), info.Sub)
		s.saveIdentity(info.Sub, info.Email, info.SlackID, info.Verification, info.YSWSEligible)
	} else {
		// Handles are public, so the "name" and "nickname" claims (real names) are ignored.
		h, err := s.createOAuthUser(info.PreferredUsername, info.Sub, sha(apiTok))
		if err != nil {
			signInFailed(w, o, 500, "Your account couldn't be created.")
			return
		}
		handle = h
		s.saveIdentity(info.Sub, info.Email, info.SlackID, info.Verification, info.YSWSEligible)
	}
	server := o.server()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	tokenPage.Execute(w, map[string]string{"Handle": handle, "Server": server, "Token": apiTok})
}

// saveIdentity stores the Hack Club identity fields programs need for the Unified DB.
// They are private: never shown on profiles, only in submissions to reviewers and webhooks.
func (s *Server) saveIdentity(sub, email, slackID, verification string, eligible *bool) {
	var el any
	if eligible != nil {
		el = *eligible
	}
	s.DB.Exec(`UPDATE users SET email = ?, slack_id = ?, verification_status = ?, ysws_eligible = ? WHERE oauth_sub = ?`,
		email, slackID, verification, el, sub)
}
