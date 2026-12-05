package main

import (
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	baseURL   = "https://www.solarweb.com"
	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36"
)

// ErrNotAuthenticated wird zurückgegeben, wenn Solar.web auf die Login-Seite umleitet.
var ErrNotAuthenticated = errors.New("nicht (mehr) angemeldet")

// Client kapselt eine Solar.web-Sitzung (Cookies) inkl. Login über login.fronius.com.
type Client struct {
	http     *http.Client
	user     string
	password string
}

func NewClient(user, password string) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		http:     &http.Client{Jar: jar, Timeout: 60 * time.Second},
		user:     user,
		password: password,
	}
}

// htmlForm ist ein minimal geparstes HTML-Formular.
type htmlForm struct {
	ID     string
	Action string
	Method string
	Fields url.Values
	Inputs []formInput
}

type formInput struct {
	Name, Type, Value string
}

var (
	reForm  = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	reInput = regexp.MustCompile(`(?is)<input\b([^>]*)>`)
	reAttr  = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
)

func parseAttrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range reAttr.FindAllStringSubmatch(s, -1) {
		v := a[2] + a[3] + a[4]
		m[strings.ToLower(a[1])] = html.UnescapeString(v)
	}
	return m
}

// parseForms extrahiert alle Formulare samt <input>-Feldern (nur Standardbibliothek, daher Regex).
func parseForms(body string) []htmlForm {
	var forms []htmlForm
	for _, fm := range reForm.FindAllStringSubmatch(body, -1) {
		attrs := parseAttrs(fm[1])
		f := htmlForm{
			ID:     attrs["id"],
			Action: attrs["action"],
			Method: strings.ToUpper(attrs["method"]),
			Fields: url.Values{},
		}
		if f.Method == "" {
			f.Method = "GET"
		}
		for _, im := range reInput.FindAllStringSubmatch(fm[2], -1) {
			ia := parseAttrs(im[1])
			in := formInput{Name: ia["name"], Type: strings.ToLower(ia["type"]), Value: ia["value"]}
			if in.Type == "" {
				in.Type = "text"
			}
			f.Inputs = append(f.Inputs, in)
			if in.Name != "" {
				f.Fields.Set(in.Name, in.Value)
			}
		}
		forms = append(forms, f)
	}
	return forms
}

// onlyHidden meldet, ob ein Formular nur versteckte Felder enthält (z. B. OIDC form_post).
func (f htmlForm) onlyHidden() bool {
	if len(f.Inputs) == 0 {
		return false
	}
	for _, in := range f.Inputs {
		switch in.Type {
		case "hidden", "submit":
		default:
			return false
		}
	}
	return true
}

func (c *Client) do(req *http.Request) (*http.Response, string, error) {
	req.Header.Set("User-Agent", userAgent)
	if req.Header.Get("Accept-Language") == "" {
		req.Header.Set("Accept-Language", "de-DE,de;q=0.9,en;q=0.8")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	return resp, string(b), nil
}

func (c *Client) get(u string) (*http.Response, string, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	return c.do(req)
}

func (c *Client) postForm(u string, v url.Values) (*http.Response, string, error) {
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(v.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.do(req)
}

func resolve(base *url.URL, ref string) (string, error) {
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	return base.ResolveReference(r).String(), nil
}

// Login meldet sich über login.fronius.com (WSO2 / OpenID Connect) bei Solar.web an.
func (c *Client) Login() error {
	if c.user == "" || c.password == "" {
		return errors.New("Benutzername und Passwort fehlen (SOLARWEB_USER / SOLARWEB_PASSWORD)")
	}

	// 1) Login anstoßen -> Redirect auf die Fronius-Login-Seite
	resp, body, err := c.get(baseURL + "/Account/ExternalLogin")
	if err != nil {
		return fmt.Errorf("Login-Seite laden: %w", err)
	}
	var loginForm *htmlForm
	for _, f := range parseForms(body) {
		if f.ID == "loginForm" || strings.Contains(f.Action, "commonauth") {
			f := f
			loginForm = &f
			break
		}
	}
	if loginForm == nil {
		return fmt.Errorf("Login-Formular nicht gefunden (URL: %s)", resp.Request.URL)
	}
	if loginForm.Fields.Get("sessionDataKey") == "" {
		return errors.New("sessionDataKey im Login-Formular nicht gefunden")
	}

	// 2) Zugangsdaten an /commonauth senden (entspricht dem JS der Login-Seite)
	v := loginForm.Fields
	v.Set("usernameUserInput", c.user)
	v.Set("username", c.user)
	v.Set("password", c.password)
	action, err := resolve(resp.Request.URL, loginForm.Action)
	if err != nil {
		return err
	}
	resp, body, err = c.postForm(action, v)
	if err != nil {
		return fmt.Errorf("Anmeldung senden: %w", err)
	}

	// 3) Auto-Submit-Formulare (OIDC response_mode=form_post) nachbilden
	for i := 0; i < 6; i++ {
		u := resp.Request.URL
		if u.Host == "login.fronius.com" {
			q := u.Query()
			if q.Get("authFailure") == "true" || strings.Contains(u.Path, "login.do") {
				msg := q.Get("errorMessage")
				if msg == "" {
					msg = q.Get("authFailureMsg")
				}
				return fmt.Errorf("Anmeldung abgelehnt (%s) – Benutzername/Passwort prüfen", strings.TrimSpace(msg))
			}
		}
		var next *htmlForm
		for _, f := range parseForms(body) {
			if f.onlyHidden() && f.Method == "POST" {
				f := f
				next = &f
				break
			}
		}
		if next == nil {
			break
		}
		target, err := resolve(u, next.Action)
		if err != nil {
			return err
		}
		resp, body, err = c.postForm(target, next.Fields)
		if err != nil {
			return fmt.Errorf("OIDC-Weiterleitung: %w", err)
		}
	}

	if resp.Request.URL.Host != "www.solarweb.com" {
		return fmt.Errorf("Anmeldung nicht abgeschlossen, Endstation: %s", resp.Request.URL.Redacted())
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("Anmeldung: HTTP %d bei %s", resp.StatusCode, resp.Request.URL.Path)
	}
	return nil
}

var reSystemID = regexp.MustCompile(`(?i)pvSystemId=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// FindPvSystemID ermittelt die ID der (ersten) PV-Anlage des Kontos.
func (c *Client) FindPvSystemID() (string, error) {
	for _, p := range []string{"/PvSystems", "/"} {
		resp, body, err := c.get(baseURL + p)
		if err != nil {
			return "", err
		}
		if resp.Request.URL.Host != "www.solarweb.com" {
			return "", ErrNotAuthenticated
		}
		if m := reSystemID.FindStringSubmatch(resp.Request.URL.String()); m != nil {
			return m[1], nil
		}
		if m := reSystemID.FindStringSubmatch(body); m != nil {
			return m[1], nil
		}
	}
	return "", errors.New("keine pvSystemId gefunden – bitte mit -system angeben")
}

// getJSON lädt einen JSON-Endpunkt der Solar.web-Oberfläche.
func (c *Client) getJSON(path string, q url.Values) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, baseURL+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/javascript, */*; q=0.01")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if resp.Request.URL.Host != "www.solarweb.com" || resp.StatusCode == http.StatusUnauthorized ||
		strings.Contains(resp.Request.URL.Path, "/Account/") {
		return nil, ErrNotAuthenticated
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "json") {
		return nil, ErrNotAuthenticated
	}
	return []byte(body), nil
}
