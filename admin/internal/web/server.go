// Package web serves the Enroll page, the device sign-in API and the admin pages.
package web

import (
	"bytes"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/cwrd1031-blip/mqvpn/admin/internal/auditlog"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/backup"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/config"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/manager"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/monitor"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/serverconf"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	cookieSession = "mqvpn_admin"
	cookieDevice  = "mqvpn_device"
	cookieCSRF    = "mqvpn_csrf"
)

// Server is the HTTP handler.
type Server struct {
	Cfg     *config.Config
	Mgr     *manager.Manager
	Mon     *monitor.Monitor
	Log     *auditlog.Log
	Backups *backup.Store
	Version string
	// OnRestore runs after a backup was restored (reload config and users).
	OnRestore func() error

	tmpl      *template.Template
	sess      *sessions
	adminLim  *limiter
	enrollLim *limiter
	mux       *http.ServeMux
	base      string // "" or "/vpn"
	flashes   flashStore
	// bcryptSem bounds concurrent password checks (bcrypt is CPU-heavy on purpose).
	bcryptSem chan struct{}
}

// New builds the server.
func New(s *Server) (*Server, error) {
	funcs := template.FuncMap{
		"fmtTime": func(t time.Time) string {
			if t.IsZero() {
				return "–"
			}
			return t.UTC().Format("2006-01-02 15:04:05")
		},
		"fmtDate": func(t time.Time) string {
			if t.IsZero() {
				return "–"
			}
			return t.UTC().Format("2006-01-02 15:04")
		},
		"join": strings.Join,
	}
	t, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	s.tmpl = t
	s.sess = newSessions(12 * time.Hour)
	s.adminLim = newLimiter(5, 15*time.Minute)
	s.enrollLim = newLimiter(5, 15*time.Minute)
	s.bcryptSem = make(chan struct{}, 4)
	s.base = strings.TrimSuffix(config.NormBase(s.Cfg.BasePath), "/")
	s.routes()
	return s, nil
}

func (s *Server) routes() {
	m := http.NewServeMux()
	sub, _ := fs.Sub(staticFS, "static")
	static := http.StripPrefix(s.base+"/static/", http.FileServer(http.FS(sub)))
	m.Handle("GET "+s.base+"/static/", cacheStatic(static))

	m.HandleFunc("GET "+s.base+"/{$}", s.enrollPage)
	m.HandleFunc("POST "+s.base+"/{$}", s.enrollSubmit)
	m.HandleFunc("POST "+s.base+"/api/enroll", s.apiEnroll)
	m.HandleFunc("GET "+s.base+"/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })

	m.HandleFunc("GET "+s.base+"/admin/login", s.adminOnly(s.loginPage))
	m.HandleFunc("POST "+s.base+"/admin/login", s.adminOnly(s.loginSubmit))
	m.HandleFunc("POST "+s.base+"/admin/logout", s.adminOnly(s.auth(s.logout)))
	m.HandleFunc("GET "+s.base+"/admin", s.adminOnly(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.base+"/admin/status", http.StatusSeeOther)
	}))
	m.HandleFunc("GET "+s.base+"/admin/{$}", s.adminOnly(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.base+"/admin/status", http.StatusSeeOther)
	}))
	m.HandleFunc("GET "+s.base+"/admin/status", s.adminOnly(s.auth(s.statusPage)))
	m.HandleFunc("GET "+s.base+"/admin/api/status", s.adminOnly(s.authAPI(s.statusAPI)))
	m.HandleFunc("GET "+s.base+"/admin/connections", s.adminOnly(s.auth(s.connectionsPage)))
	m.HandleFunc("POST "+s.base+"/admin/connections/add", s.adminOnly(s.auth(s.connAdd)))
	m.HandleFunc("POST "+s.base+"/admin/connections/action", s.adminOnly(s.auth(s.connAction)))
	m.HandleFunc("GET "+s.base+"/admin/connections/link", s.adminOnly(s.auth(s.connLink)))
	m.HandleFunc("GET "+s.base+"/admin/log", s.adminOnly(s.auth(s.logPage)))
	m.HandleFunc("GET "+s.base+"/admin/backups", s.adminOnly(s.auth(s.backupsPage)))
	m.HandleFunc("POST "+s.base+"/admin/backups/restore", s.adminOnly(s.auth(s.backupRestore)))
	m.HandleFunc("GET "+s.base+"/admin/backups/download", s.adminOnly(s.auth(s.backupDownload)))
	m.HandleFunc("GET "+s.base+"/admin/settings", s.adminOnly(s.auth(s.settingsPage)))
	m.HandleFunc("POST "+s.base+"/admin/settings", s.adminOnly(s.auth(s.settingsSave)))
	m.HandleFunc("POST "+s.base+"/admin/settings/password", s.adminOnly(s.auth(s.passwordSave)))
	if s.base != "" {
		m.HandleFunc("GET "+s.base, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, s.base+"/", http.StatusMovedPermanently)
		})
	}
	s.mux = m
}

func cacheStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		h.ServeHTTP(w, r)
	})
}

// ServeHTTP adds the security headers.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	if s.secure(r) {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	s.mux.ServeHTTP(w, r)
}

func (s *Server) secure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return s.Cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) ip(r *http.Request) string { return clientIP(r, s.Cfg.TrustProxy) }

func (s *Server) cookiePath() string {
	if s.base == "" {
		return "/"
	}
	return s.base + "/"
}

// ---------- page data ----------

type page struct {
	Title        string
	Icon         string
	Base         string
	CSRF         string
	User         string
	Nav          string
	Flash        string
	FlashKind    string
	PendingCount int
	Data         any
}

func (s *Server) render(w http.ResponseWriter, name string, p *page) {
	p.Base = s.base
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, p); err != nil {
		log.Printf("template %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}

func qrDataURL(text string) (template.URL, error) {
	png, err := qrcode.Encode(text, qrcode.Medium, 512)
	if err != nil {
		return "", err
	}
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)), nil
}

// safeLink marks a link we built ourselves as a URL the template may use.
func safeLink(l string) template.URL {
	if strings.HasPrefix(l, "mqvpn://") {
		return template.URL(l)
	}
	return ""
}

// ---------- flash messages ----------

// Messages shown after a redirect are kept on the server and the URL only
// carries a random id, so nobody can make the pages show a text of their own
// with a crafted link.

type flashMsg struct {
	kind, msg string
	expires   time.Time
}

type flashStore struct {
	mu sync.Mutex
	m  map[string]flashMsg
}

func (f *flashStore) put(kind, msg string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]flashMsg{}
	}
	now := time.Now()
	if len(f.m) > 1000 {
		for k, v := range f.m {
			if now.After(v.expires) {
				delete(f.m, k)
			}
		}
		if len(f.m) > 5000 {
			f.m = map[string]flashMsg{}
		}
	}
	id := randHex(8)
	f.m[id] = flashMsg{kind: kind, msg: msg, expires: now.Add(2 * time.Minute)}
	return id
}

func (f *flashStore) take(id string) (flashMsg, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[id]
	if !ok {
		return v, false
	}
	delete(f.m, id)
	return v, time.Now().Before(v.expires)
}

// flashParam returns "m=<id>" for a message to show after the redirect.
func (s *Server) flashParam(kind, msg string) string {
	return "m=" + s.flashes.put(kind, msg)
}

func (s *Server) redirectFlash(w http.ResponseWriter, r *http.Request, path, kind, msg string) {
	http.Redirect(w, r, s.base+path+"?"+s.flashParam(kind, msg), http.StatusSeeOther)
}

func urlEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (s *Server) flashFrom(r *http.Request, p *page) {
	id := r.URL.Query().Get("m")
	if id == "" {
		return
	}
	if f, ok := s.flashes.take(id); ok {
		p.Flash, p.FlashKind = f.msg, f.kind
	}
}

// ---------- admin access ----------

// syncPasswords picks up a password set with `mqvpn-admin passwd`. The caller
// holds the Cfg lock. A new admin password signs everyone out.
func (s *Server) syncPasswords() {
	if s.Cfg.ReloadHashes() {
		s.sess.dropAll()
	}
}

// adminOnly hides the admin pages from outside the VPN when admin_vpn_only is set.
func (s *Server) adminOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.Cfg.Lock()
		s.syncPasswords()
		vpnOnly := s.Cfg.AdminVPNOnly
		s.Cfg.Unlock()
		if vpnOnly && !s.fromVPN(r) {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

func (s *Server) fromVPN(r *http.Request) bool {
	a, err := netip.ParseAddr(s.ip(r))
	if err != nil {
		return false
	}
	a = a.Unmap()
	if a.IsLoopback() {
		return true
	}
	conf, err := s.Mgr.Conf()
	if err != nil {
		return false
	}
	p, err := netip.ParsePrefix(conf.Subnet)
	return err == nil && p.Masked().Contains(a)
}

type ctxSession struct{}

func (s *Server) currentSession(r *http.Request) *session {
	c, err := r.Cookie(cookieSession)
	if err != nil {
		return nil
	}
	return s.sess.get(c.Value)
}

type authedHandler func(w http.ResponseWriter, r *http.Request, ss *session)

func (s *Server) auth(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ss := s.currentSession(r)
		if ss == nil {
			http.Redirect(w, r, s.base+"/admin/login", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			if err := r.ParseForm(); err != nil || !sameToken(r.PostForm.Get("csrf"), ss.csrf) {
				http.Error(w, "The form expired. Go back, reload the page and try again.", http.StatusForbidden)
				return
			}
		}
		h(w, r, ss)
	}
}

func (s *Server) authAPI(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ss := s.currentSession(r)
		if ss == nil {
			http.Error(w, `{"ok":false,"error":"login"}`, http.StatusUnauthorized)
			return
		}
		h(w, r, ss)
	}
}

func (s *Server) adminPage(r *http.Request, ss *session, title, nav string) *page {
	p := &page{Title: title, Nav: nav, CSRF: ss.csrf, User: ss.user}
	if conns, err := s.Mgr.List(); err == nil {
		for _, c := range conns {
			if c.Status == "pending" {
				p.PendingCount++
			}
		}
	}
	s.flashFrom(r, p)
	return p
}

func (s *Server) anonCSRF(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(cookieCSRF); err == nil && len(c.Value) == 32 {
		return c.Value
	}
	v := randHex(16)
	http.SetCookie(w, &http.Cookie{Name: cookieCSRF, Value: v, Path: s.cookiePath(), HttpOnly: true,
		Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
	return v
}

func (s *Server) checkAnonCSRF(r *http.Request) bool {
	c, err := r.Cookie(cookieCSRF)
	return err == nil && c.Value != "" && sameToken(r.PostForm.Get("csrf"), c.Value)
}

func sameToken(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ---------- login ----------

func (s *Server) checkLogin(wantUser, hash, user, pw string) bool {
	if len(pw) > 200 || len(user) > 200 {
		return false
	}
	s.bcryptSem <- struct{}{}
	defer func() { <-s.bcryptSem }()
	return checkLogin(wantUser, hash, user, pw)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.currentSession(r) != nil {
		http.Redirect(w, r, s.base+"/admin/status", http.StatusSeeOther)
		return
	}
	p := &page{Title: "Admin sign in", Icon: "admin_panel_settings", CSRF: s.anonCSRF(w, r)}
	s.flashFrom(r, p)
	s.render(w, "login", p)
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	ip := s.ip(r)
	if err := r.ParseForm(); err != nil || !s.checkAnonCSRF(r) {
		s.redirectFlash(w, r, "/admin/login", "error", "The form expired. Try again.")
		return
	}
	if b, d := s.adminLim.blocked(ip); b {
		s.redirectFlash(w, r, "/admin/login", "error", fmt.Sprintf("Too many failed sign-ins. Try again in %d minutes.", int(d.Minutes())+1))
		return
	}
	s.Cfg.Lock()
	wantUser, hash := s.Cfg.AdminUser, s.Cfg.AdminHash
	s.Cfg.Unlock()
	user := r.PostForm.Get("username")
	if !s.checkLogin(wantUser, hash, user, r.PostForm.Get("password")) {
		locked := s.adminLim.fail(ip)
		detail := ""
		if locked {
			detail = "IP locked for 15 minutes"
		}
		s.Log.Add(auditlog.Event{Actor: "admin", IP: ip, Action: "login_failed", Detail: detail})
		s.redirectFlash(w, r, "/admin/login", "error", "Wrong username or password.")
		return
	}
	s.adminLim.ok(ip)
	id, _ := s.sess.create(user)
	http.SetCookie(w, &http.Cookie{Name: cookieSession, Value: id, Path: s.cookiePath() + "admin", HttpOnly: true,
		Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
	s.Log.Add(auditlog.Event{Actor: "admin", IP: ip, Action: "login"})
	http.Redirect(w, r, s.base+"/admin/status", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, ss *session) {
	if c, err := r.Cookie(cookieSession); err == nil {
		s.sess.drop(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieSession, Value: "", Path: s.cookiePath() + "admin", MaxAge: -1,
		HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, s.base+"/admin/login", http.StatusSeeOther)
}

// ---------- status ----------

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request, ss *session) {
	s.render(w, "status", s.adminPage(r, ss, "Status", "status"))
}

func (s *Server) statusAPI(w http.ResponseWriter, r *http.Request, ss *session) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(s.Mon.View())
}

// ---------- connections ----------

type connRow struct {
	manager.Conn
	Online bool
}

func (s *Server) connectionsPage(w http.ResponseWriter, r *http.Request, ss *session) {
	p := s.adminPage(r, ss, "Connections", "connections")
	conns, err := s.Mgr.List()
	if err != nil {
		p.Flash, p.FlashKind = err.Error(), "error"
	}
	online := map[string]bool{}
	for _, c := range s.Mon.View().Clients {
		online[c.User] = true
	}
	var rows []connRow
	// Pending first, so they are seen.
	sort.SliceStable(conns, func(i, j int) bool { return conns[i].Status == "pending" && conns[j].Status != "pending" })
	for _, c := range conns {
		rows = append(rows, connRow{Conn: c, Online: online[c.Name]})
	}
	free := 0
	globalKey := false
	if conf, err := s.Mgr.Conf(); err == nil {
		globalKey = conf.AuthKey != ""
		if pfx, err := netip.ParsePrefix(conf.Subnet); err == nil {
			total := (1 << (32 - pfx.Bits())) - 3
			used := 0
			for _, c := range conns {
				if c.IP != "" {
					used++
				}
			}
			free = total - used
			if free < 0 {
				free = 0
			}
		}
	}
	s.Cfg.Lock()
	perDay := s.Cfg.EnrollPerDay
	s.Cfg.Unlock()
	p.Data = map[string]any{"Conns": rows, "FreeIPs": free, "EnrolledToday": s.Mgr.EnrolledToday(), "PerDay": perDay, "GlobalKey": globalKey}
	s.render(w, "connections", p)
}

func (s *Server) result(w http.ResponseWriter, r *http.Request, path, okMsg string, warn, err error) {
	switch {
	case err != nil:
		s.redirectFlash(w, r, path, "error", err.Error())
	case warn != nil:
		s.redirectFlash(w, r, path, "warn", warn.Error())
	default:
		s.redirectFlash(w, r, path, "ok", okMsg)
	}
}

func (s *Server) connAdd(w http.ResponseWriter, r *http.Request, ss *session) {
	name := strings.TrimSpace(r.PostForm.Get("name"))
	warn, err := s.Mgr.Add(name, "", manager.SourceManual)
	if err == nil {
		s.Log.Add(auditlog.Event{Actor: ss.user, IP: s.ip(r), Action: "add", Target: name})
		http.Redirect(w, r, s.base+"/admin/connections/link?name="+urlEscape(name)+s.warnQuery(warn), http.StatusSeeOther)
		return
	}
	s.result(w, r, "/admin/connections", "", nil, err)
}

func (s *Server) warnQuery(warn error) string {
	if warn == nil {
		return ""
	}
	return "&" + s.flashParam("warn", warn.Error())
}

func (s *Server) connAction(w http.ResponseWriter, r *http.Request, ss *session) {
	name := r.PostForm.Get("name")
	action := r.PostForm.Get("action")
	var warn, err error
	var msg, logAction string
	switch action {
	case "disable":
		warn, err = s.Mgr.Disable(name)
		msg, logAction = name+" is disabled.", "disable"
	case "enable":
		warn, err = s.Mgr.Enable(name)
		msg, logAction = name+" is enabled.", "enable"
	case "approve":
		warn, err = s.Mgr.Enable(name)
		msg, logAction = name+" is approved. The device gets its connection when it signs in again.", "approve"
	case "newkey":
		warn, err = s.Mgr.RotateKey(name)
		msg, logAction = name+" has a new key. Send the new link to the device.", "new_key"
	case "remove":
		d, _ := s.Mgr.Get(name)
		warn, err = s.Mgr.Remove(name)
		msg, logAction = name+" is removed.", "remove"
		if d.Pending {
			logAction, msg = "reject", name+" is rejected."
		}
	default:
		err = errors.New("unknown action")
	}
	if err == nil {
		s.Log.Add(auditlog.Event{Actor: ss.user, IP: s.ip(r), Action: logAction, Target: name})
	}
	if err == nil && action == "newkey" && warn == nil {
		http.Redirect(w, r, s.base+"/admin/connections/link?name="+urlEscape(name)+"&"+s.flashParam("ok", msg), http.StatusSeeOther)
		return
	}
	s.result(w, r, "/admin/connections", msg, warn, err)
}

func (s *Server) connLink(w http.ResponseWriter, r *http.Request, ss *session) {
	name := r.URL.Query().Get("name")
	l, err := s.Mgr.Link(name)
	if err != nil {
		s.redirectFlash(w, r, "/admin/connections", "error", err.Error())
		return
	}
	qr, err := qrDataURL(l)
	if err != nil {
		s.redirectFlash(w, r, "/admin/connections", "error", err.Error())
		return
	}
	p := s.adminPage(r, ss, "Connection "+name, "connections")
	p.Data = map[string]any{"Name": name, "Link": l, "QR": qr}
	s.render(w, "link", p)
}

// ---------- log ----------

func (s *Server) logPage(w http.ResponseWriter, r *http.Request, ss *session) {
	p := s.adminPage(r, ss, "Log", "log")
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	p.Data = map[string]any{"Q": q, "Events": s.Log.Query(q, 500)}
	s.render(w, "log", p)
}

// ---------- backups ----------

func (s *Server) backupsPage(w http.ResponseWriter, r *http.Request, ss *session) {
	p := s.adminPage(r, ss, "Backups", "backups")
	list, err := s.Backups.List()
	if err != nil {
		p.Flash, p.FlashKind = err.Error(), "error"
	}
	p.Data = map[string]any{"List": list}
	s.render(w, "backups", p)
}

func (s *Server) backupRestore(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.PostForm.Get("id")
	if err := s.Backups.Restore(id); err != nil {
		s.redirectFlash(w, r, "/admin/backups", "error", "Restore failed: "+err.Error())
		return
	}
	var warn error
	if s.OnRestore != nil {
		warn = s.OnRestore()
	}
	s.Log.Add(auditlog.Event{Actor: ss.user, IP: s.ip(r), Action: "restore", Target: id})
	if warn != nil {
		s.redirectFlash(w, r, "/admin/backups", "warn", "Restored, but: "+warn.Error())
		return
	}
	s.redirectFlash(w, r, "/admin/backups", "ok", "Backup "+id+" is restored.")
}

func (s *Server) backupDownload(w http.ResponseWriter, r *http.Request, ss *session) {
	id := r.URL.Query().Get("id")
	if !backup.ValidID(id) {
		http.NotFound(w, r)
		return
	}
	var buf bytes.Buffer
	if err := s.Backups.WriteTarGz(id, &buf); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="mqvpn-backup-`+id+`.tar.gz"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}

// ---------- settings ----------

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, ss *session) {
	p := s.adminPage(r, ss, "Settings", "settings")
	conf, _ := s.Mgr.Conf()
	listenPort, subnet := 0, ""
	if conf != nil {
		listenPort, subnet = conf.ListenPort(), conf.Subnet
	}
	s.Cfg.Lock()
	vpnPort := s.Cfg.VPNPort
	if vpnPort == 0 {
		vpnPort = listenPort
	}
	base := ""
	if s.base != "" {
		base = s.base
	}
	p.Data = map[string]any{
		"Host": s.Cfg.Host, "VPNPort": vpnPort, "ListenPort": listenPort, "Subnet": subnet,
		"EnrollEnabled": s.Cfg.EnrollEnabled, "RequireApproval": s.Cfg.RequireApproval,
		"EnrollUser": s.Cfg.EnrollUser, "PerDay": s.Cfg.EnrollPerDay, "AdminVPNOnly": s.Cfg.AdminVPNOnly,
		"Version": s.Version, "ConfPath": s.Cfg.ServerConf, "TLSMode": s.Cfg.TLSMode, "BasePath": base,
	}
	s.Cfg.Unlock()
	s.render(w, "settings", p)
}

// ValidHost accepts an IPv4/IPv6 address or a DNS name.
func ValidHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request, ss *session) {
	f := r.PostForm
	host := strings.TrimSpace(f.Get("host"))
	if !ValidHost(host) {
		s.redirectFlash(w, r, "/admin/settings", "error", "Enter a valid IP address or domain name.")
		return
	}
	vpnPort, err := strconv.Atoi(f.Get("vpn_port"))
	if err != nil || vpnPort < 1 || vpnPort > 65535 {
		s.redirectFlash(w, r, "/admin/settings", "error", "The VPN port must be 1-65535.")
		return
	}
	perDay, err := strconv.Atoi(f.Get("enroll_per_day"))
	if err != nil || perDay < 0 || perDay > 1000 {
		s.redirectFlash(w, r, "/admin/settings", "error", "New devices per day must be 0-1000.")
		return
	}
	enrollUser := strings.TrimSpace(f.Get("enroll_user"))
	if enrollUser == "" || len(enrollUser) > 64 {
		s.redirectFlash(w, r, "/admin/settings", "error", "Enter a shared account username.")
		return
	}
	vpnOnly := f.Get("admin_vpn_only") == "1"
	if vpnOnly && !s.fromVPN(r) {
		s.redirectFlash(w, r, "/admin/settings", "error", "You are not connected through the VPN: turning on \"admin pages only from inside the VPN\" now would lock you out.")
		return
	}
	conf, _ := s.Mgr.Conf()
	if _, err := s.Backups.Create("settings"); err != nil {
		s.redirectFlash(w, r, "/admin/settings", "error", "Backup failed, nothing changed: "+err.Error())
		return
	}
	s.Cfg.Lock()
	s.syncPasswords() // Save writes the hashes too: never an outdated one
	old := struct {
		host                    string
		vpnPort, perDay         int
		enroll, approval, vpnOn bool
		enrollUser              string
	}{s.Cfg.Host, s.Cfg.VPNPort, s.Cfg.EnrollPerDay, s.Cfg.EnrollEnabled, s.Cfg.RequireApproval, s.Cfg.AdminVPNOnly, s.Cfg.EnrollUser}
	hostChanged := s.Cfg.Host != host
	s.Cfg.Host = host
	if conf != nil && vpnPort == conf.ListenPort() {
		s.Cfg.VPNPort = 0
	} else {
		s.Cfg.VPNPort = vpnPort
	}
	s.Cfg.EnrollEnabled = f.Get("enroll_enabled") == "1"
	s.Cfg.RequireApproval = f.Get("require_approval") == "1"
	s.Cfg.EnrollUser = enrollUser
	s.Cfg.EnrollPerDay = perDay
	s.Cfg.AdminVPNOnly = vpnOnly
	err = s.Cfg.Save()
	if err != nil {
		// Nothing was saved: keep running with the old values too.
		s.Cfg.Host, s.Cfg.VPNPort, s.Cfg.EnrollPerDay = old.host, old.vpnPort, old.perDay
		s.Cfg.EnrollEnabled, s.Cfg.RequireApproval, s.Cfg.AdminVPNOnly = old.enroll, old.approval, old.vpnOn
		s.Cfg.EnrollUser = old.enrollUser
	}
	s.Cfg.Unlock()
	if err != nil {
		s.redirectFlash(w, r, "/admin/settings", "error", "Saving failed: "+err.Error())
		return
	}
	s.Log.Add(auditlog.Event{Actor: ss.user, IP: s.ip(r), Action: "settings", Detail: fmt.Sprintf("host=%s vpn_port=%d enroll=%v approval=%v per_day=%d admin_vpn_only=%v",
		host, vpnPort, f.Get("enroll_enabled") == "1", f.Get("require_approval") == "1", perDay, vpnOnly)})
	msg := "Settings saved."
	if hostChanged && s.Cfg.TLSMode == config.TLSAuto {
		msg += " Restart mqvpn-admin (systemctl restart mqvpn-admin) to get an HTTPS certificate for the new address."
	}
	s.redirectFlash(w, r, "/admin/settings", "ok", msg)
}

func (s *Server) passwordSave(w http.ResponseWriter, r *http.Request, ss *session) {
	f := r.PostForm
	which := f.Get("which")
	s.Cfg.Lock()
	adminHash := s.Cfg.AdminHash
	s.Cfg.Unlock()
	if !s.checkLogin(ss.user, adminHash, ss.user, f.Get("current")) {
		s.Log.Add(auditlog.Event{Actor: ss.user, IP: s.ip(r), Action: "password_failed", Detail: which})
		s.redirectFlash(w, r, "/admin/settings", "error", "The current admin password is wrong.")
		return
	}
	np, np2 := f.Get("new"), f.Get("new2")
	min := 10
	if which == "enroll" {
		min = 8
	}
	if np != np2 {
		s.redirectFlash(w, r, "/admin/settings", "error", "The two new passwords are different.")
		return
	}
	if len(np) < min || len(np) > 200 {
		s.redirectFlash(w, r, "/admin/settings", "error", fmt.Sprintf("The new password needs at least %d characters.", min))
		return
	}
	h, err := HashPassword(np)
	if err != nil {
		s.redirectFlash(w, r, "/admin/settings", "error", err.Error())
		return
	}
	s.Backups.Create("password change")
	s.Cfg.Lock()
	s.syncPasswords()
	oldAdmin, oldEnroll := s.Cfg.AdminHash, s.Cfg.EnrollHash
	switch which {
	case "admin":
		s.Cfg.AdminHash = h
	case "enroll":
		s.Cfg.EnrollHash = h
	default:
		s.Cfg.Unlock()
		s.redirectFlash(w, r, "/admin/settings", "error", "Unknown password.")
		return
	}
	err = s.Cfg.Save()
	if err != nil {
		s.Cfg.AdminHash, s.Cfg.EnrollHash = oldAdmin, oldEnroll
	}
	s.Cfg.Unlock()
	if err != nil {
		s.redirectFlash(w, r, "/admin/settings", "error", "Saving failed: "+err.Error())
		return
	}
	s.Log.Add(auditlog.Event{Actor: ss.user, IP: s.ip(r), Action: "password", Detail: which})
	if which == "admin" {
		// Sign everyone out, then sign this browser in again.
		s.sess.dropAll()
		id, _ := s.sess.create(ss.user)
		http.SetCookie(w, &http.Cookie{Name: cookieSession, Value: id, Path: s.cookiePath() + "admin", HttpOnly: true,
			Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
		s.redirectFlash(w, r, "/admin/settings", "ok", "Admin password changed. Other browsers are signed out.")
		return
	}
	s.redirectFlash(w, r, "/admin/settings", "ok", "Shared account password changed.")
}

// ---------- enroll (web) ----------

func (s *Server) enrollConf() (enabled bool, user, hash string, perDay int, approval bool) {
	s.Cfg.Lock()
	defer s.Cfg.Unlock()
	s.syncPasswords()
	return s.Cfg.EnrollEnabled && s.Cfg.EnrollHash != "", s.Cfg.EnrollUser, s.Cfg.EnrollHash, s.Cfg.EnrollPerDay, s.Cfg.RequireApproval
}

func (s *Server) enrollPage(w http.ResponseWriter, r *http.Request) {
	enabled, _, _, _, _ := s.enrollConf()
	p := &page{Title: "Get a VPN connection", Icon: "vpn_lock", CSRF: s.anonCSRF(w, r)}
	s.flashFrom(r, p)
	p.Data = map[string]any{"Disabled": !enabled, "Username": "", "Device": ""}
	s.render(w, "enroll", p)
}

func (s *Server) deviceID(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(cookieDevice); err == nil && len(c.Value) == 32 {
		return c.Value
	}
	v := randHex(16)
	http.SetCookie(w, &http.Cookie{Name: cookieDevice, Value: v, Path: s.cookiePath(), HttpOnly: true,
		Secure: s.secure(r), SameSite: http.SameSiteLaxMode, MaxAge: 5 * 365 * 24 * 3600})
	return v
}

// enrollErr is an error with a code for the app API.
type enrollErr struct {
	code   string
	status int
	msg    string
}

func (e *enrollErr) Error() string { return e.msg }

func (s *Server) doEnroll(r *http.Request, user, pw, device, deviceID string) (manager.EnrollResult, error) {
	ip := s.ip(r)
	enabled, wantUser, hash, perDay, approval := s.enrollConf()
	if !enabled {
		return manager.EnrollResult{}, &enrollErr{"enroll_disabled", http.StatusForbidden, "Device sign-in is turned off. Ask the administrator for a connection link."}
	}
	if b, d := s.enrollLim.blocked(ip); b {
		return manager.EnrollResult{}, &enrollErr{"locked", http.StatusTooManyRequests, fmt.Sprintf("Too many failed sign-ins. Try again in %d minutes.", int(d.Minutes())+1)}
	}
	if !s.checkLogin(wantUser, hash, user, pw) {
		locked := s.enrollLim.fail(ip)
		detail := ""
		if locked {
			detail = "IP locked for 15 minutes"
		}
		s.Log.Add(auditlog.Event{Actor: "enroll", IP: ip, Action: "enroll_failed", Detail: detail})
		return manager.EnrollResult{}, &enrollErr{"bad_login", http.StatusForbidden, "Wrong username or password."}
	}
	s.enrollLim.ok(ip)
	res, err := s.Mgr.Enroll(device, deviceID, perDay, approval)
	switch {
	case errors.Is(err, manager.ErrDailyLimit):
		s.Log.Add(auditlog.Event{Actor: "enroll", IP: ip, Action: "enroll_limit", Detail: device})
		return res, &enrollErr{"daily_limit", http.StatusTooManyRequests, err.Error()}
	case errors.Is(err, manager.ErrIsDisabled):
		return res, &enrollErr{"device_disabled", http.StatusForbidden, "This device's connection is disabled. Ask the administrator."}
	case err != nil:
		log.Printf("enroll: %v", err)
		msg := "The server could not create the connection. Ask the administrator."
		if errors.Is(err, serverconf.ErrSubnetFull) {
			msg = "The VPN has no free address left. Ask the administrator."
		}
		return res, &enrollErr{"server_error", http.StatusInternalServerError, msg}
	}
	if !res.Reused {
		detail := "label: " + device
		if res.Pending {
			detail += " (waiting for approval)"
		}
		s.Log.Add(auditlog.Event{Actor: "enroll", IP: ip, Action: "enroll", Target: res.Name, Detail: detail})
	}
	return res, nil
}

func (s *Server) enrollSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || !s.checkAnonCSRF(r) {
		s.redirectFlash(w, r, "/", "error", "The form expired. Try again.")
		return
	}
	f := r.PostForm
	device := strings.TrimSpace(f.Get("device"))
	devID := s.deviceID(w, r)
	res, err := s.doEnroll(r, f.Get("username"), f.Get("password"), device, devID)
	if err != nil {
		p := &page{Title: "Get a VPN connection", Icon: "vpn_lock", CSRF: s.anonCSRF(w, r), Flash: err.Error(), FlashKind: "error"}
		enabled, _, _, _, _ := s.enrollConf()
		p.Data = map[string]any{"Disabled": !enabled, "Username": f.Get("username"), "Device": device}
		s.render(w, "enroll", p)
		return
	}
	if res.Pending {
		p := &page{Title: "Waiting for approval", Icon: "hourglass_top"}
		p.Data = map[string]any{"Name": res.Name}
		s.render(w, "enroll_pending", p)
		return
	}
	qr, err := qrDataURL(res.Link)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	p := &page{Title: "Your VPN connection", Icon: "check_circle"}
	p.Data = map[string]any{"Name": res.Name, "Link": safeLink(res.Link), "QR": qr}
	s.render(w, "enroll_result", p)
}

// ---------- enroll (app API) ----------

type apiEnrollReq struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	DeviceName string `json:"device_name"`
	DeviceID   string `json:"device_id"`
}

type apiEnrollResp struct {
	OK      bool   `json:"ok"`
	Status  string `json:"status,omitempty"` // ready | pending
	Name    string `json:"name,omitempty"`
	Link    string `json:"link,omitempty"`
	Error   string `json:"error,omitempty"`   // code
	Message string `json:"message,omitempty"` // English text for the user
}

func (s *Server) apiEnroll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	var req apiEnrollReq
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(apiEnrollResp{Error: "bad_request", Message: "Bad request."})
		return
	}
	if len(req.DeviceID) < 16 || len(req.DeviceID) > 128 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(apiEnrollResp{Error: "bad_request", Message: "Missing device id."})
		return
	}
	if strings.TrimSpace(req.DeviceName) == "" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(apiEnrollResp{Error: "bad_request", Message: "Enter a device name."})
		return
	}
	res, err := s.doEnroll(r, req.Username, req.Password, req.DeviceName, "app:"+req.DeviceID)
	if err != nil {
		var ee *enrollErr
		code, status := "server_error", http.StatusInternalServerError
		if errors.As(err, &ee) {
			code, status = ee.code, ee.status
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(apiEnrollResp{Error: code, Message: err.Error()})
		return
	}
	if res.Pending {
		json.NewEncoder(w).Encode(apiEnrollResp{OK: true, Status: "pending", Name: res.Name,
			Message: "Waiting for the administrator to approve this device."})
		return
	}
	json.NewEncoder(w).Encode(apiEnrollResp{OK: true, Status: "ready", Name: res.Name, Link: res.Link})
}
