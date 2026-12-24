// Package manager owns the VPN users: server.conf User lines, the live
// server (control API) and mqvpn-admin's own record of each device.
package manager

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cwrd1031-blip/mqvpn/admin/internal/backup"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/control"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/link"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/serverconf"
)

// Sources of a device.
const (
	SourceManual = "manual"
	SourceEnroll = "enroll"
	SourceConfig = "config" // found in server.conf, not created here
)

// Device is mqvpn-admin's record of one VPN user.
type Device struct {
	Name       string    `json:"name"`
	Label      string    `json:"label,omitempty"` // device name typed at enrollment
	Source     string    `json:"source"`
	DeviceHash string    `json:"device_hash,omitempty"` // sha256 of the device id sent by the app/browser
	Created    time.Time `json:"created"`
	Disabled   bool      `json:"disabled,omitempty"`
	Pending    bool      `json:"pending,omitempty"`
	// Key and IP are kept here only while the user is not in server.conf
	// (disabled or pending), so that it can come back unchanged.
	Key      string    `json:"key,omitempty"`
	IP       string    `json:"ip,omitempty"`
	LastSeen time.Time `json:"last_seen,omitempty"`
}

type state struct {
	Devices    map[string]*Device `json:"devices"`
	EnrollDays map[string]int     `json:"enroll_days"` // YYYY-MM-DD -> enrollments
}

// Manager serializes every change.
type Manager struct {
	mu        sync.Mutex
	confPath  string
	statePath string
	ctl       *control.Client
	backups   *backup.Store
	st        state
	// LinkHost returns the public host and port for links.
	LinkHost func(conf *serverconf.Config) (string, int)
}

// Errors shown to users.
var (
	ErrNotFound   = errors.New("no such connection")
	ErrExists     = errors.New("a connection with that name already exists")
	ErrBadName    = errors.New("name must be 1-63 characters: letters, digits, dot, dash or underscore")
	ErrLastUser   = errors.New("this is the last user and the server has no shared key: removing it would lock everyone out")
	ErrNotPending = errors.New("this connection is not waiting for approval")
	ErrIsDisabled = errors.New("this connection is disabled")
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,63}$`)

// New loads the state file and server.conf.
func New(confPath, dataDir string, ctl *control.Client, backups *backup.Store) (*Manager, error) {
	m := &Manager{
		confPath:  confPath,
		statePath: filepath.Join(dataDir, "state.json"),
		ctl:       ctl,
		backups:   backups,
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	if err := m.loadState(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	conf, err := serverconf.Load(confPath)
	if err != nil {
		return nil, err
	}
	m.adopt(conf)
	return m, m.saveState()
}

// StatePath is the state file (for backups).
func (m *Manager) StatePath() string { return m.statePath }

// loadState reads the state file. On an error the state in memory stays as
// it was.
func (m *Manager) loadState() error {
	st := state{Devices: map[string]*Device{}, EnrollDays: map[string]int{}}
	data, err := os.ReadFile(m.statePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(data, &st); err != nil {
			return fmt.Errorf("%s: %w", m.statePath, err)
		}
	}
	if st.Devices == nil {
		st.Devices = map[string]*Device{}
	}
	if st.EnrollDays == nil {
		st.EnrollDays = map[string]int{}
	}
	m.st = st
	return nil
}

func (m *Manager) saveState() error {
	data, err := json.MarshalIndent(&m.st, "", "  ")
	if err != nil {
		return err
	}
	return serverconf.WriteFile(m.statePath, append(data, '\n'))
}

// adopt records users found in server.conf that mqvpn-admin does not know.
func (m *Manager) adopt(conf *serverconf.Config) {
	for _, u := range conf.Users {
		if d, ok := m.st.Devices[u.Name]; ok {
			if d.Disabled || d.Pending {
				// Edited by hand back into server.conf: it is active again.
				d.Disabled, d.Pending, d.Key, d.IP = false, false, "", ""
			}
			continue
		}
		m.st.Devices[u.Name] = &Device{Name: u.Name, Source: SourceConfig, Created: time.Now().UTC()}
	}
	// Forget active devices that were removed from server.conf by hand.
	for name, d := range m.st.Devices {
		if d.Disabled || d.Pending {
			continue
		}
		if _, ok := conf.User(name); !ok {
			delete(m.st.Devices, name)
		}
	}
}

// Reload re-reads server.conf (after a restore or a hand edit) and brings
// the live server in line with it.
func (m *Manager) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadState(); err != nil {
		return err
	}
	conf, err := serverconf.Load(m.confPath)
	if err != nil {
		return err
	}
	m.adopt(conf)
	if err := m.saveState(); err != nil {
		return err
	}
	return m.syncServer(conf)
}

func (m *Manager) syncServer(conf *serverconf.Config) error {
	live, err := m.ctl.ListUsers()
	if err != nil {
		return err
	}
	want := map[string]bool{}
	var errs []string
	for _, u := range conf.Users {
		want[u.Name] = true
		if err := m.ctl.AddUser(u.Name, u.Key, u.IP); err != nil {
			errs = append(errs, u.Name+": "+err.Error())
		}
	}
	for _, n := range live {
		if !want[n] {
			if err := m.ctl.RemoveUser(n); err != nil {
				errs = append(errs, n+": "+err.Error())
			}
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Conn is one connection as the pages show it.
type Conn struct {
	Device
	IP     string
	Status string // active, disabled, pending
	HasKey bool
}

// List returns every connection sorted by name.
func (m *Manager) List() ([]Conn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	conf, err := serverconf.Load(m.confPath)
	if err != nil {
		return nil, err
	}
	var out []Conn
	for _, d := range m.st.Devices {
		c := Conn{Device: *d}
		c.Key = ""
		switch {
		case d.Pending:
			c.Status, c.IP = "pending", d.IP
		case d.Disabled:
			c.Status, c.IP = "disabled", d.IP
		default:
			c.Status = "active"
			if u, ok := conf.User(d.Name); ok {
				c.IP = u.IP
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// Get returns one device.
func (m *Manager) Get(name string) (Device, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.st.Devices[name]
	if !ok {
		return Device{}, false
	}
	return *d, true
}

// NewKey returns a random key like `mqvpn --genkey` (32 bytes, base64).
func NewKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func (m *Manager) reservedIPs() []string {
	var ips []string
	for _, d := range m.st.Devices {
		if (d.Disabled || d.Pending) && d.IP != "" {
			ips = append(ips, d.IP)
		}
	}
	return ips
}

// commit backs up, writes server.conf + state, then applies live changes.
// The live step's error is returned as a warning: the files are already right
// and the server reads them at its next start.
//
// Callers change the state in memory before they call it. When nothing could
// be saved, memory goes back to what the state file holds, so that a failed
// change does not show up in the lists until the next restart.
func (m *Manager) commit(reason string, conf *serverconf.Config, live func() error) (warning error, err error) {
	defer func() {
		if err != nil {
			if lerr := m.loadState(); lerr != nil {
				err = fmt.Errorf("%w (and the saved state could not be read again: %v)", err, lerr)
			}
		}
	}()
	if m.backups != nil {
		if _, err := m.backups.Create(reason); err != nil {
			return nil, fmt.Errorf("backup failed, nothing changed: %w", err)
		}
	}
	if conf != nil {
		if err := conf.Save(); err != nil {
			return nil, err
		}
	}
	if err := m.saveState(); err != nil {
		return nil, err
	}
	if live != nil {
		if err := live(); err != nil {
			return fmt.Errorf("saved, but the running server was not updated (%v); it applies at the next server restart", err), nil
		}
	}
	return nil, nil
}

func (m *Manager) loadConf() (*serverconf.Config, error) {
	return serverconf.Load(m.confPath)
}

// Add creates an active connection with a new key and the next free address.
func (m *Manager) Add(name, label, source string) (warning error, err error) {
	if !nameRe.MatchString(name) {
		return nil, ErrBadName
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.st.Devices[name]; ok {
		return nil, ErrExists
	}
	conf, err := m.loadConf()
	if err != nil {
		return nil, err
	}
	if _, ok := conf.User(name); ok {
		return nil, ErrExists
	}
	ip, err := conf.NextFreeIP(m.reservedIPs()...)
	if err != nil {
		return nil, err
	}
	u := serverconf.User{Name: name, Key: NewKey(), IP: ip}
	conf.SetUsers(append(conf.Users, u))
	m.st.Devices[name] = &Device{Name: name, Label: label, Source: source, Created: time.Now().UTC()}
	return m.commit("add "+name, conf, func() error { return m.ctl.AddUser(u.Name, u.Key, u.IP) })
}

func (m *Manager) lastUserGuard(conf *serverconf.Config, name string) error {
	if conf.AuthKey != "" {
		return nil
	}
	if len(conf.Users) == 1 && conf.Users[0].Name == name {
		return ErrLastUser
	}
	return nil
}

func removeUser(users []serverconf.User, name string) []serverconf.User {
	var out []serverconf.User
	for _, u := range users {
		if u.Name != name {
			out = append(out, u)
		}
	}
	return out
}

// Remove deletes a connection for good.
func (m *Manager) Remove(name string) (warning error, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.st.Devices[name]
	if !ok {
		return nil, ErrNotFound
	}
	conf, err := m.loadConf()
	if err != nil {
		return nil, err
	}
	active := !d.Disabled && !d.Pending
	if active {
		if err := m.lastUserGuard(conf, name); err != nil {
			return nil, err
		}
		conf.SetUsers(removeUser(conf.Users, name))
	} else {
		conf = nil
	}
	delete(m.st.Devices, name)
	var live func() error
	if active {
		live = func() error { return m.ctl.RemoveUser(name) }
	}
	return m.commit("remove "+name, conf, live)
}

// Disable takes a connection out of the server but keeps its key and address.
func (m *Manager) Disable(name string) (warning error, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.st.Devices[name]
	if !ok {
		return nil, ErrNotFound
	}
	if d.Disabled || d.Pending {
		return nil, nil
	}
	conf, err := m.loadConf()
	if err != nil {
		return nil, err
	}
	u, ok := conf.User(name)
	if !ok {
		return nil, ErrNotFound
	}
	if err := m.lastUserGuard(conf, name); err != nil {
		return nil, err
	}
	conf.SetUsers(removeUser(conf.Users, name))
	d.Disabled, d.Key, d.IP = true, u.Key, u.IP
	return m.commit("disable "+name, conf, func() error { return m.ctl.RemoveUser(name) })
}

// Enable puts a disabled connection back, with its old key, or approves a
// pending one.
func (m *Manager) Enable(name string) (warning error, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.st.Devices[name]
	if !ok {
		return nil, ErrNotFound
	}
	if !d.Disabled && !d.Pending {
		return nil, nil
	}
	conf, err := m.loadConf()
	if err != nil {
		return nil, err
	}
	ip := d.IP
	// The old address may have been taken meanwhile (by a hand edit).
	for _, u := range conf.Users {
		if u.IP == ip {
			ip = ""
		}
	}
	if ip == "" {
		var others []string
		for _, o := range m.reservedIPs() {
			if o != d.IP {
				others = append(others, o)
			}
		}
		if ip, err = conf.NextFreeIP(others...); err != nil {
			return nil, err
		}
	}
	key := d.Key
	if key == "" {
		key = NewKey()
	}
	u := serverconf.User{Name: name, Key: key, IP: ip}
	conf.SetUsers(append(conf.Users, u))
	reason := "enable "
	if d.Pending {
		reason = "approve "
	}
	d.Disabled, d.Pending, d.Key, d.IP = false, false, "", ""
	return m.commit(reason+name, conf, func() error { return m.ctl.AddUser(u.Name, u.Key, u.IP) })
}

// RotateKey gives a connection a new key; the old link stops working.
func (m *Manager) RotateKey(name string) (warning error, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.st.Devices[name]
	if !ok {
		return nil, ErrNotFound
	}
	key := NewKey()
	if d.Disabled || d.Pending {
		d.Key = key
		return m.commit("new key "+name, nil, nil)
	}
	conf, err := m.loadConf()
	if err != nil {
		return nil, err
	}
	var u serverconf.User
	users := conf.Users
	found := false
	for i := range users {
		if users[i].Name == name {
			users[i].Key = key
			u = users[i]
			found = true
		}
	}
	if !found {
		return nil, ErrNotFound
	}
	conf.SetUsers(users)
	return m.commit("new key "+name, conf, func() error {
		// Remove first so that a connected device is dropped right away.
		m.ctl.RemoveUser(name)
		return m.ctl.AddUser(u.Name, u.Key, u.IP)
	})
}

// Link returns the mqvpn:// link of an active connection.
func (m *Manager) Link(name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.st.Devices[name]
	if !ok {
		return "", ErrNotFound
	}
	if d.Pending {
		return "", ErrNotPending
	}
	if d.Disabled {
		return "", ErrIsDisabled
	}
	conf, err := m.loadConf()
	if err != nil {
		return "", err
	}
	u, ok := conf.User(name)
	if !ok {
		return "", ErrNotFound
	}
	return m.linkFor(conf, u.Key)
}

func (m *Manager) linkFor(conf *serverconf.Config, key string) (string, error) {
	host, port := "", conf.ListenPort()
	if m.LinkHost != nil {
		host, port = m.LinkHost(conf)
	}
	if host == "" {
		return "", errors.New("the server address is not set (Settings → Server address)")
	}
	pin := ""
	if conf.Cert != "" {
		p, self, err := link.CertPin(conf.Cert)
		if err != nil {
			return "", fmt.Errorf("cannot read the VPN certificate: %w", err)
		}
		if self {
			pin = p
		}
	}
	return link.Format(host, port, key, pin)
}

// HashDeviceID hashes a device id for storage.
func HashDeviceID(id string) string {
	if id == "" {
		return ""
	}
	s := sha256.Sum256([]byte("mqvpn-admin-device:" + id))
	return hex.EncodeToString(s[:])
}

// EnrollResult tells the enroll page what happened.
type EnrollResult struct {
	Name    string
	Pending bool
	Link    string
	Reused  bool
}

// ErrDailyLimit is returned when enroll_per_day is reached.
var ErrDailyLimit = errors.New("the daily limit of new devices is reached; try again tomorrow or ask the administrator")

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// cleanLabel drops control characters and keeps at most 60 characters.
func cleanLabel(label string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(label) {
		if unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			continue
		}
		if n == 60 {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// foldGroups maps accented Latin letters (Vietnamese and common European
// ones) to ASCII so that "Điện thoại Lan" becomes "dien-thoai-lan".
var foldGroups = []struct{ to, from string }{
	{"a", "àáảãạăằắẳẵặâầấẩẫậäåāą"},
	{"e", "èéẻẽẹêềếểễệëēęě"},
	{"i", "ìíỉĩịïīį"},
	{"o", "òóỏõọôồốổỗộơờớởỡợöøō"},
	{"u", "ùúủũụưừứửữựüūůű"},
	{"y", "ỳýỷỹỵÿ"},
	{"d", "đď"},
	{"c", "çćč"},
	{"n", "ñńň"},
	{"s", "śšş"},
	{"z", "źżž"},
	{"r", "ř"},
	{"t", "ť"},
	{"l", "ł"},
	{"ss", "ß"},
}

var foldMap = func() map[rune]string {
	m := map[rune]string{}
	for _, g := range foldGroups {
		for _, r := range g.from {
			m[r] = g.to
		}
	}
	return m
}()

func foldASCII(s string) string {
	var b strings.Builder
	for _, r := range s {
		if t, ok := foldMap[r]; ok {
			b.WriteString(t)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func slug(label string) string {
	s := slugRe.ReplaceAllString(foldASCII(strings.ToLower(label)), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" {
		s = "device"
	}
	return s
}

func randSuffix() string {
	const alpha = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 4)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alpha))))
		b[i] = alpha[n.Int64()]
	}
	return string(b)
}

// Enroll gives the device with deviceID its connection: the existing one
// when the device enrolled before, otherwise a new one (pending when
// approval is required). perDay 0 means no limit.
func (m *Manager) Enroll(label, deviceID string, perDay int, requireApproval bool) (EnrollResult, error) {
	label = cleanLabel(label)
	if label == "" {
		return EnrollResult{}, errors.New("enter a device name")
	}
	res, known, err := m.enrollLocked(label, HashDeviceID(deviceID), perDay, requireApproval)
	if err != nil || !known || res.Pending {
		return res, err
	}
	// A device that enrolled before: its link, read outside the lock (Link takes it).
	res.Link, err = m.Link(res.Name)
	return res, err
}

// enrollLocked is Enroll under the lock. known reports a device that
// enrolled before, whose link the caller still has to read.
func (m *Manager) enrollLocked(label, h string, perDay int, requireApproval bool) (res EnrollResult, known bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h != "" {
		for _, d := range m.st.Devices {
			if d.DeviceHash != h {
				continue
			}
			if d.Disabled {
				return EnrollResult{Name: d.Name}, true, ErrIsDisabled
			}
			return EnrollResult{Name: d.Name, Pending: d.Pending, Reused: true}, true, nil
		}
	}
	day := time.Now().UTC().Format("2006-01-02")
	if perDay > 0 && m.st.EnrollDays[day] >= perDay {
		return EnrollResult{}, false, ErrDailyLimit
	}
	var name string
	for i := 0; i < 20; i++ {
		name = slug(label) + "-" + randSuffix()
		if _, ok := m.st.Devices[name]; !ok {
			break
		}
	}
	conf, err := m.loadConf()
	if err != nil {
		return EnrollResult{}, false, err
	}
	ip, err := conf.NextFreeIP(m.reservedIPs()...)
	if err != nil {
		return EnrollResult{}, false, err
	}
	// Forget old counters; count this device only now that it has an address.
	for d := range m.st.EnrollDays {
		if d < time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02") {
			delete(m.st.EnrollDays, d)
		}
	}
	m.st.EnrollDays[day]++
	if requireApproval {
		m.st.Devices[name] = &Device{Name: name, Label: label, Source: SourceEnroll, DeviceHash: h,
			Created: time.Now().UTC(), Pending: true, Key: NewKey(), IP: ip}
		_, err = m.commit("enroll "+name+" (pending)", nil, nil)
		return EnrollResult{Name: name, Pending: true}, false, err
	}
	u := serverconf.User{Name: name, Key: NewKey(), IP: ip}
	conf.SetUsers(append(conf.Users, u))
	m.st.Devices[name] = &Device{Name: name, Label: label, Source: SourceEnroll, DeviceHash: h, Created: time.Now().UTC()}
	if _, err := m.commit("enroll "+name, conf, func() error { return m.ctl.AddUser(u.Name, u.Key, u.IP) }); err != nil {
		return EnrollResult{}, false, err
	}
	l, err := m.linkFor(conf, u.Key)
	if err != nil {
		return EnrollResult{Name: name}, false, err
	}
	return EnrollResult{Name: name, Link: l}, false, nil
}

// Touch records that the named users were seen online now.
func (m *Manager) Touch(names []string) {
	if len(names) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	changed := false
	for _, n := range names {
		if d, ok := m.st.Devices[n]; ok {
			if now.Sub(d.LastSeen) > time.Minute {
				changed = true
			}
			d.LastSeen = now
		}
	}
	if changed {
		m.saveState()
	}
}

// EnrolledToday returns today's enrollment count.
func (m *Manager) EnrolledToday() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.EnrollDays[time.Now().UTC().Format("2006-01-02")]
}

// ConfPath returns the server.conf path.
func (m *Manager) ConfPath() string { return m.confPath }

// Conf returns a fresh parse of server.conf.
func (m *Manager) Conf() (*serverconf.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadConf()
}
