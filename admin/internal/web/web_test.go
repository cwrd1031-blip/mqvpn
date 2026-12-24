package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cwrd1031-blip/mqvpn/admin/internal/auditlog"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/backup"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/config"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/control"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/control/fakectl"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/manager"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/monitor"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/serverconf"
)

const (
	adminPW  = "adminpassword1"
	enrollPW = "userpass1"
)

type env struct {
	t       *testing.T
	ts      *httptest.Server
	srv     *Server
	cfg     *config.Config
	fc      *fakectl.Server
	base    string
	cfgPath string
}

func writeCert(t *testing.T, path string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "t"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
}

func newEnv(t *testing.T, mod func(c *config.Config)) *env {
	t.Helper()
	dir := t.TempDir()
	cert := filepath.Join(dir, "server.crt")
	writeCert(t, cert)
	conf := filepath.Join(dir, "server.conf")
	os.WriteFile(conf, []byte("[Interface]\nListen = 0.0.0.0:443\nSubnet = 10.9.0.0/24\n[TLS]\nCert = "+cert+"\n[Auth]\nUser = master:mk:10.9.0.2\n"), 0o600)
	fc, err := fakectl.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fc.Close)
	cfg := config.Defaults()
	cfg.Host = "vpn.example.com"
	cfg.ServerConf = conf
	cfg.ControlAddr = fc.Addr
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.AdminUser = "admin"
	cfg.AdminHash, _ = HashPassword(adminPW)
	cfg.EnrollEnabled = true
	cfg.EnrollUser = "user"
	cfg.EnrollHash, _ = HashPassword(enrollPW)
	cfg.EnrollPerDay = 10
	cfg.SetPath(filepath.Join(dir, "config.json"))
	if mod != nil {
		mod(cfg)
	}
	ctl := control.New(fc.Addr)
	bk := &backup.Store{Dir: filepath.Join(dir, "backups"), Keep: 5, Files: map[string]string{"server.conf": conf}}
	mgr, err := manager.New(conf, cfg.DataDir, ctl, bk)
	if err != nil {
		t.Fatal(err)
	}
	mgr.LinkHost = func(c *serverconf.Config) (string, int) { return cfg.Host, c.ListenPort() }
	alog, err := auditlog.Open(cfg.DataDir, 90, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(&Server{Cfg: cfg, Mgr: mgr, Mon: monitor.New(ctl, time.Hour), Log: alog, Backups: bk, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return &env{t: t, ts: ts, srv: srv, cfg: cfg, fc: fc, base: strings.TrimSuffix(config.NormBase(cfg.BasePath), "/"), cfgPath: filepath.Join(dir, "config.json")}
}

func (e *env) client() *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: e.ts.Client().Transport, Jar: jar}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func (e *env) url(p string) string { return e.ts.URL + e.base + p }

var csrfRe = regexp.MustCompile(`name="csrf" value="([0-9a-f]+)"`)

func (e *env) get(c *http.Client, p string) (*http.Response, string) {
	e.t.Helper()
	r, err := c.Get(e.url(p))
	if err != nil {
		e.t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return r, string(b)
}

func (e *env) post(c *http.Client, p string, v url.Values) (*http.Response, string) {
	e.t.Helper()
	r, err := c.PostForm(e.url(p), v)
	if err != nil {
		e.t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return r, string(b)
}

func csrfOf(t *testing.T, body string) string {
	t.Helper()
	m := csrfRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no csrf token in page")
	}
	return m[1]
}

func (e *env) login(c *http.Client) string {
	e.t.Helper()
	_, body := e.get(c, "/admin/login")
	r, _ := e.post(c, "/admin/login", url.Values{"csrf": {csrfOf(e.t, body)}, "username": {"admin"}, "password": {adminPW}})
	if r.StatusCode != http.StatusSeeOther || !strings.HasSuffix(r.Header.Get("Location"), "/admin/status") {
		e.t.Fatalf("login: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	_, body = e.get(c, "/admin/connections")
	return csrfOf(e.t, body)
}

func TestHeadersAndAuthRequired(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client()
	r, _ := e.get(c, "/")
	for _, h := range []string{"Content-Security-Policy", "X-Frame-Options", "Strict-Transport-Security", "X-Content-Type-Options"} {
		if r.Header.Get(h) == "" {
			t.Errorf("missing header %s", h)
		}
	}
	for _, p := range []string{"/admin/status", "/admin/connections", "/admin/log", "/admin/backups", "/admin/settings", "/admin/connections/link?name=master"} {
		r, _ := e.get(c, p)
		if r.StatusCode != http.StatusSeeOther || !strings.HasSuffix(r.Header.Get("Location"), "/admin/login") {
			t.Errorf("%s without login: %d", p, r.StatusCode)
		}
	}
	r, _ = e.get(c, "/admin/api/status")
	if r.StatusCode != http.StatusUnauthorized {
		t.Errorf("status API without login: %d", r.StatusCode)
	}
	r, _ = e.post(c, "/admin/connections/add", url.Values{"name": {"evil"}})
	if r.StatusCode != http.StatusSeeOther {
		t.Errorf("add without login: %d", r.StatusCode)
	}
	if _, ok := e.fc.Users()["evil"]; ok {
		t.Fatal("connection added without login")
	}
}

func TestLoginCSRFAndActions(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client()
	// Login without the CSRF cookie/token fails.
	r, _ := e.post(e.client(), "/admin/login", url.Values{"username": {"admin"}, "password": {adminPW}})
	if loc := r.Header.Get("Location"); strings.HasSuffix(loc, "/admin/status") {
		t.Fatal("login without CSRF token accepted")
	}
	tok := e.login(c)
	// Action with a wrong token is refused.
	r, _ = e.post(c, "/admin/connections/add", url.Values{"csrf": {"0000"}, "name": {"x1"}})
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("bad csrf: %d", r.StatusCode)
	}
	r, _ = e.post(c, "/admin/connections/add", url.Values{"csrf": {tok}, "name": {"laptop"}})
	if r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "/admin/connections/link?name=laptop") {
		t.Fatalf("add: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if _, ok := e.fc.Users()["laptop"]; !ok {
		t.Fatal("laptop not live")
	}
	_, body := e.get(c, "/admin/connections/link?name=laptop")
	if !strings.Contains(body, "mqvpn://vpn.example.com:443?key=") || !strings.Contains(body, "data:image/png;base64,") {
		t.Fatal("link page without link or QR")
	}
	// Flash text only comes from the server.
	r, _ = e.post(c, "/admin/connections/action", url.Values{"csrf": {tok}, "name": {"laptop"}, "action": {"disable"}})
	loc := r.Header.Get("Location")
	if strings.Contains(loc, "disabled") || !strings.Contains(loc, "m=") {
		t.Fatalf("flash should be an id: %s", loc)
	}
	u := mustURL(e.ts.URL + loc)
	_, body = e.get(c, u.RequestURI()[len(e.base):])
	if !strings.Contains(body, "laptop is disabled.") {
		t.Fatal("flash not shown")
	}
	_, body = e.get(c, "/admin/connections?f=Your+password+expired&fk=error")
	if strings.Contains(body, "password expired") {
		t.Fatal("text from the URL shown as a message")
	}
	if _, ok := e.fc.Users()["laptop"]; ok {
		t.Fatal("disabled connection still live")
	}
	// Status API works when signed in.
	r, body = e.get(c, "/admin/api/status")
	var v map[string]any
	if r.StatusCode != 200 || json.Unmarshal([]byte(body), &v) != nil {
		t.Fatalf("status API: %d %s", r.StatusCode, body)
	}
	// Logout ends the session.
	e.post(c, "/admin/logout", url.Values{"csrf": {tok}})
	r, _ = e.get(c, "/admin/status")
	if r.StatusCode != http.StatusSeeOther {
		t.Fatal("still signed in after logout")
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func TestCookieFlags(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client()
	r, body := e.get(c, "/admin/login")
	for _, ck := range r.Cookies() {
		if !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
			t.Errorf("csrf cookie flags: %+v", ck)
		}
	}
	r, _ = e.post(c, "/admin/login", url.Values{"csrf": {csrfOf(t, body)}, "username": {"admin"}, "password": {adminPW}})
	found := false
	for _, ck := range r.Cookies() {
		if ck.Name == cookieSession {
			found = true
			if !ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/admin" {
				t.Errorf("session cookie: %+v", ck)
			}
		}
	}
	if !found {
		t.Fatal("no session cookie")
	}
}

func TestLockout(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client()
	for i := 0; i < 5; i++ {
		_, body := e.get(c, "/admin/login")
		e.post(c, "/admin/login", url.Values{"csrf": {csrfOf(t, body)}, "username": {"admin"}, "password": {"wrong"}})
	}
	_, body := e.get(c, "/admin/login")
	r, _ := e.post(c, "/admin/login", url.Values{"csrf": {csrfOf(t, body)}, "username": {"admin"}, "password": {adminPW}})
	if strings.HasSuffix(r.Header.Get("Location"), "/admin/status") {
		t.Fatal("right password accepted while locked out")
	}
	// The API enroll limiter is separate from the admin one, and locks too.
	for i := 0; i < 5; i++ {
		apiEnroll(t, e, "user", "wrong", "dev", "0123456789abcdef0123")
	}
	code, resp := apiEnroll(t, e, "user", enrollPW, "dev", "0123456789abcdef0123")
	if code != http.StatusTooManyRequests || resp["error"] != "locked" {
		t.Fatalf("enroll lockout: %d %v", code, resp)
	}
}

func apiEnroll(t *testing.T, e *env, user, pw, dev, id string) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"username": user, "password": pw, "device_name": dev, "device_id": id})
	r, err := e.ts.Client().Post(e.url("/api/enroll"), "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var out map[string]any
	json.NewDecoder(r.Body).Decode(&out)
	return r.StatusCode, out
}

func TestAPIEnroll(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.EnrollPerDay = 1 })
	code, r := apiEnroll(t, e, "user", "bad", "Phone", "0123456789abcdef0001")
	if code != http.StatusForbidden || r["error"] != "bad_login" {
		t.Fatalf("bad login: %d %v", code, r)
	}
	code, r = apiEnroll(t, e, "user", enrollPW, "Phone", "short")
	if code != http.StatusBadRequest {
		t.Fatalf("short id: %d", code)
	}
	code, r = apiEnroll(t, e, "user", enrollPW, "Phone", "0123456789abcdef0001")
	if code != 200 || r["status"] != "ready" || !strings.HasPrefix(r["link"].(string), "mqvpn://") {
		t.Fatalf("enroll: %d %v", code, r)
	}
	name := r["name"].(string)
	code, r = apiEnroll(t, e, "user", enrollPW, "Phone", "0123456789abcdef0001")
	if code != 200 || r["name"] != name {
		t.Fatalf("re-enroll: %d %v", code, r)
	}
	code, r = apiEnroll(t, e, "user", enrollPW, "Other", "0123456789abcdef0002")
	if code != http.StatusTooManyRequests || r["error"] != "daily_limit" {
		t.Fatalf("daily limit: %d %v", code, r)
	}
	e.cfg.EnrollEnabled = false
	code, r = apiEnroll(t, e, "user", enrollPW, "Phone", "0123456789abcdef0001")
	if r["error"] != "enroll_disabled" {
		t.Fatalf("disabled: %d %v", code, r)
	}
	// Not JSON.
	resp, _ := e.ts.Client().Post(e.url("/api/enroll"), "application/json", strings.NewReader("{"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad json: %d", resp.StatusCode)
	}
	// Too big a body.
	resp, _ = e.ts.Client().Post(e.url("/api/enroll"), "application/json", strings.NewReader(`{"username":"`+strings.Repeat("a", 70000)+`"}`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("huge body: %d", resp.StatusCode)
	}
}

func TestWebEnroll(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.RequireApproval = true })
	c := e.client()
	_, body := e.get(c, "/")
	tok := csrfOf(t, body)
	r, _ := e.post(c, "/", url.Values{"username": {"user"}, "password": {enrollPW}, "device": {"Laptop"}})
	if r.StatusCode == 200 {
		t.Fatal("web enroll without CSRF token accepted")
	}
	_, body = e.post(c, "/", url.Values{"csrf": {tok}, "username": {"user"}, "password": {enrollPW}, "device": {"<b>Laptop</b>"}})
	if !strings.Contains(body, "Waiting for approval") {
		t.Fatalf("expected pending page: %s", body)
	}
	if strings.Contains(body, "<b>Laptop") {
		t.Fatal("device name not escaped")
	}
}

func TestVPNOnlyAndBasePath(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.AdminVPNOnly = true; c.BasePath = "/vpn"; c.TrustProxy = true })
	c := e.client()
	// From the VPN subnet (via the proxy header): admin pages answer.
	req, _ := http.NewRequest("GET", e.url("/admin/login"), nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 10.9.0.5")
	r, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("admin from VPN: %d", r.StatusCode)
	}
	// From outside: 404, a spoofed first entry does not help.
	req, _ = http.NewRequest("GET", e.url("/admin/login"), nil)
	req.Header.Set("X-Forwarded-For", "10.9.0.5, 203.0.113.9")
	r, _ = c.Do(req)
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("admin from outside: %d", r.StatusCode)
	}
	// The enroll page stays public; paths outside the base are not served.
	req, _ = http.NewRequest("GET", e.url("/"), nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	r, _ = c.Do(req)
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("enroll page under /vpn: %d", r.StatusCode)
	}
	r, _ = c.Get(e.ts.URL + "/admin/login")
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("/admin outside base path: %d", r.StatusCode)
	}
}

func TestLimKey(t *testing.T) {
	if limKey("2001:db8:1:2:3:4:5:6") != limKey("2001:db8:1:2:ffff::1") {
		t.Fatal("IPv6 addresses of one /64 must share a lockout")
	}
	if limKey("192.0.2.1") == limKey("192.0.2.2") {
		t.Fatal("IPv4 addresses must not share a lockout")
	}
}

func TestSettingsAndPassword(t *testing.T) {
	e := newEnv(t, nil)
	c := e.client()
	tok := e.login(c)
	other := e.client()
	e.login(other)
	base := url.Values{"csrf": {tok}, "host": {"vpn.example.com"}, "vpn_port": {"443"}, "enroll_per_day": {"5"}, "enroll_user": {"user"}, "enroll_enabled": {"1"}}
	v := url.Values{}
	for k, x := range base {
		v[k] = x
	}
	// (The test client is on 127.0.0.1, which counts as inside: turning it on is allowed here.)
	v.Set("admin_vpn_only", "1")
	e.post(c, "/admin/settings", v)
	if !e.cfg.AdminVPNOnly {
		t.Fatal("admin_vpn_only not saved")
	}
	v.Del("admin_vpn_only")
	v.Set("host", "bad host")
	e.post(c, "/admin/settings", v)
	if e.cfg.Host != "vpn.example.com" {
		t.Fatal("invalid host saved")
	}
	v.Set("host", "1.2.3.4")
	v.Set("vpn_port", "8443")
	if r, _ := e.post(c, "/admin/settings", v); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("settings: %d", r.StatusCode)
	} else {
		_, body := e.get(c, strings.TrimPrefix(mustURL(e.ts.URL+r.Header.Get("Location")).RequestURI(), e.base))
		if !strings.Contains(body, "Settings saved.") {
			i := strings.Index(body, "flash")
			t.Logf("flash: %.300s", body[max(i, 0):])
		}
	}
	if e.cfg.Host != "1.2.3.4" || e.cfg.VPNPort != 8443 || e.cfg.EnrollPerDay != 5 {
		t.Fatalf("settings not saved: %+v", e.cfg)
	}
	// Password change needs the current password and signs other browsers out.
	e.post(c, "/admin/settings/password", url.Values{"csrf": {tok}, "which": {"admin"}, "current": {"wrong"}, "new": {"newadminpass1"}, "new2": {"newadminpass1"}})
	if !checkLogin("admin", e.cfg.AdminHash, "admin", adminPW) {
		t.Fatal("password changed without the current password")
	}
	e.post(c, "/admin/settings/password", url.Values{"csrf": {tok}, "which": {"admin"}, "current": {adminPW}, "new": {"short"}, "new2": {"short"}})
	if !checkLogin("admin", e.cfg.AdminHash, "admin", adminPW) {
		t.Fatal("short password accepted")
	}
	e.post(c, "/admin/settings/password", url.Values{"csrf": {tok}, "which": {"admin"}, "current": {adminPW}, "new": {"newadminpass1"}, "new2": {"newadminpass1"}})
	if !checkLogin("admin", e.cfg.AdminHash, "admin", "newadminpass1") {
		t.Fatal("password not changed")
	}
	if r, _ := e.get(other, "/admin/status"); r.StatusCode != http.StatusSeeOther {
		t.Fatal("other browser still signed in after the password change")
	}
	if r, _ := e.get(c, "/admin/status"); r.StatusCode != 200 {
		t.Fatal("this browser signed out after its own password change")
	}
}

// A password set with `mqvpn-admin passwd` while the service runs works at
// once, and later saves of the web pages keep it.
func TestPasswordChangedInFile(t *testing.T) {
	e := newEnv(t, nil)
	e.cfg.Lock()
	err := e.cfg.Save()
	e.cfg.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	c := e.client()
	e.login(c)
	setInFile := func(admin, enroll string) *config.Config {
		t.Helper()
		f, err := config.Load(e.cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if admin != "" {
			f.AdminHash, _ = HashPassword(admin)
		}
		if enroll != "" {
			f.EnrollHash, _ = HashPassword(enroll)
		}
		if err := f.Save(); err != nil {
			t.Fatal(err)
		}
		return f
	}

	// Shared account: in use at once, admin stays signed in, settings keep it.
	f := setInFile("", "newshared1")
	if _, _, hash, _, _ := e.srv.enrollConf(); hash != f.EnrollHash {
		t.Fatal("new shared password not in use")
	}
	_, body := e.get(c, "/admin/settings")
	m := csrfRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("signed out by a new shared password")
	}
	f = setInFile("", "newshared2")
	e.post(c, "/admin/settings", url.Values{"csrf": {m[1]}, "host": {"1.2.3.4"}, "vpn_port": {"443"}, "enroll_per_day": {"5"}, "enroll_user": {"user"}, "enroll_enabled": {"1"}})
	got, err := config.Load(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "1.2.3.4" || got.EnrollHash != f.EnrollHash {
		t.Fatalf("settings save: host %q, new shared password kept: %v", got.Host, got.EnrollHash == f.EnrollHash)
	}

	// Admin: open sessions end and only the new password signs in.
	f = setInFile("newadminpass1", "")
	if r, _ := e.get(c, "/admin/status"); r.StatusCode != http.StatusSeeOther {
		t.Fatal("still signed in after the admin password changed")
	}
	if e.cfg.AdminHash != f.AdminHash {
		t.Fatal("new admin password not in use")
	}

	// A broken file changes nothing.
	os.WriteFile(e.cfgPath, []byte("{"), 0o600)
	e.get(c, "/admin/login")
	if e.cfg.AdminHash != f.AdminHash {
		t.Fatal("broken file changed the password")
	}
}

type xffTransport struct {
	rt http.RoundTripper
	ip string
}

func (x xffTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Forwarded-For", x.ip)
	return x.rt.RoundTrip(r)
}

func TestVPNOnlyRefusedFromOutside(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.TrustProxy = true })
	c := e.client()
	c.Transport = xffTransport{c.Transport, "198.51.100.20"}
	tok := e.login(c)
	e.post(c, "/admin/settings", url.Values{"csrf": {tok}, "host": {"vpn.example.com"}, "vpn_port": {"443"},
		"enroll_per_day": {"5"}, "enroll_user": {"user"}, "admin_vpn_only": {"1"}})
	if e.cfg.AdminVPNOnly {
		t.Fatal("admin_vpn_only turned on from outside the VPN")
	}
	// The lockout counts the address from the proxy header, not the proxy's own.
	c = e.client()
	c.Transport = xffTransport{c.Transport, "198.51.100.20"}
	for i := 0; i < 5; i++ {
		_, body := e.get(c, "/admin/login")
		e.post(c, "/admin/login", url.Values{"csrf": {csrfOf(t, body)}, "username": {"admin"}, "password": {"x"}})
	}
	if b, _ := e.srv.adminLim.blocked("198.51.100.20"); !b {
		t.Fatal("client address not locked")
	}
	if b, _ := e.srv.adminLim.blocked("127.0.0.1"); b {
		t.Fatal("proxy address locked")
	}
}
