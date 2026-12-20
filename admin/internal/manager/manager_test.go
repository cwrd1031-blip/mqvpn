package manager

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cwrd1031-blip/mqvpn/admin/internal/backup"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/control"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/control/fakectl"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/serverconf"
)

const testConf = `[Interface]
Listen = 0.0.0.0:443
Subnet = 10.9.0.0/29

[TLS]
Cert = CERTPATH

[Auth]
User = master:masterkey:10.9.0.2
`

func setup(t *testing.T) (*Manager, *fakectl.Server, string) {
	t.Helper()
	dir := t.TempDir()
	conf := filepath.Join(dir, "server.conf")
	cert := filepath.Join(dir, "server.crt")
	writeCert(t, cert)
	if err := os.WriteFile(conf, []byte(strings.Replace(testConf, "CERTPATH", cert, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	fc, err := fakectl.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fc.Close)
	bk := &backup.Store{Dir: filepath.Join(dir, "backups"), Keep: 5, Files: map[string]string{"server.conf": conf}}
	m, err := New(conf, filepath.Join(dir, "data"), control.New(fc.Addr), bk)
	if err != nil {
		t.Fatal(err)
	}
	m.LinkHost = func(c *serverconf.Config) (string, int) { return "vpn.example.com", c.ListenPort() }
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	return m, fc, conf
}

func writeCert(t *testing.T, path string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func confUsers(t *testing.T, path string) map[string]serverconf.User {
	t.Helper()
	c, err := serverconf.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]serverconf.User{}
	for _, u := range c.Users {
		out[u.Name] = u
	}
	return out
}

func TestAddDisableEnableRemove(t *testing.T) {
	m, fc, conf := setup(t)
	if _, ok := fc.Users()["master"]; !ok {
		t.Fatal("Reload did not push master to the server")
	}
	if _, err := m.Add("laptop", "", SourceManual); err != nil {
		t.Fatal(err)
	}
	u := confUsers(t, conf)["laptop"]
	if u.Key == "" || u.IP != "10.9.0.3" {
		t.Fatalf("laptop in server.conf: %+v", u)
	}
	if fc.Users()["laptop"] != u.Key {
		t.Fatal("laptop not live")
	}
	if _, err := m.Add("laptop", "", SourceManual); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate add: %v", err)
	}
	for _, bad := range []string{"", "a b", "x:y", strings.Repeat("a", 64), "../x", "ü"} {
		if _, err := m.Add(bad, "", SourceManual); err == nil {
			t.Fatalf("Add(%q) accepted", bad)
		}
	}
	if _, err := m.Disable("laptop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := confUsers(t, conf)["laptop"]; ok {
		t.Fatal("disabled user still in server.conf")
	}
	if _, ok := fc.Users()["laptop"]; ok {
		t.Fatal("disabled user still live")
	}
	// Its address stays reserved while disabled.
	if _, err := m.Add("phone", "", SourceManual); err != nil {
		t.Fatal(err)
	}
	if ip := confUsers(t, conf)["phone"].IP; ip == "10.9.0.3" {
		t.Fatal("reserved address of a disabled connection was reused")
	}
	if _, err := m.Enable("laptop"); err != nil {
		t.Fatal(err)
	}
	if got := confUsers(t, conf)["laptop"]; got.Key != u.Key || got.IP != u.IP {
		t.Fatalf("enable changed key or ip: %+v", got)
	}
	oldKey := u.Key
	if _, err := m.RotateKey("laptop"); err != nil {
		t.Fatal(err)
	}
	if k := confUsers(t, conf)["laptop"].Key; k == oldKey || fc.Users()["laptop"] != k {
		t.Fatal("new key not applied")
	}
	l, err := m.Link("laptop")
	if err != nil || !strings.HasPrefix(l, "mqvpn://vpn.example.com:443?key=") {
		t.Fatalf("link %q %v", l, err)
	}
	if _, err := m.Remove("laptop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Get("laptop"); ok {
		t.Fatal("removed device still in state")
	}
}

func TestLastUserGuard(t *testing.T) {
	m, _, _ := setup(t)
	if _, err := m.Remove("master"); !errors.Is(err, ErrLastUser) {
		t.Fatalf("remove last user: %v", err)
	}
	if _, err := m.Disable("master"); !errors.Is(err, ErrLastUser) {
		t.Fatalf("disable last user: %v", err)
	}
}

func TestSubnetFull(t *testing.T) {
	m, _, _ := setup(t)
	// /29: .1 server, .2 master, .3-.6 free, .7 broadcast.
	for i := 0; i < 4; i++ {
		if _, err := m.Add("d"+string(rune('a'+i)), "", SourceManual); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Add("de", "", SourceManual); !errors.Is(err, serverconf.ErrSubnetFull) {
		t.Fatalf("expected subnet full, got %v", err)
	}
}

func TestEnroll(t *testing.T) {
	m, fc, conf := setup(t)
	r1, err := m.Enroll("Lan's  Phone\x00\u202e", "device-id-0000000001", 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r1.Name, "lan-s-phone-") || r1.Link == "" || r1.Pending || r1.Reused {
		t.Fatalf("first enroll: %+v", r1)
	}
	if d, _ := m.Get(r1.Name); d.Label != "Lan's  Phone" {
		t.Fatalf("label not cleaned: %q", d.Label)
	}
	if _, ok := fc.Users()[r1.Name]; !ok {
		t.Fatal("enrolled device not live")
	}
	// Same device again: same connection, not counted.
	r2, err := m.Enroll("other name", "device-id-0000000001", 2, false)
	if err != nil || r2.Name != r1.Name || !r2.Reused || r2.Link != r1.Link {
		t.Fatalf("re-enroll: %+v %v", r2, err)
	}
	if _, err := m.Enroll("tablet", "device-id-0000000002", 2, false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Enroll("third", "device-id-0000000003", 2, false); !errors.Is(err, ErrDailyLimit) {
		t.Fatalf("daily limit: %v", err)
	}
	// A disabled device does not get its connection back by signing in.
	if _, err := m.Disable(r1.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Enroll("x", "device-id-0000000001", 0, false); !errors.Is(err, ErrIsDisabled) {
		t.Fatalf("disabled re-enroll: %v", err)
	}
	_ = conf
}

func TestEnrollApproval(t *testing.T) {
	m, fc, conf := setup(t)
	r, err := m.Enroll("Pixel", "device-id-0000000009", 0, true)
	if err != nil || !r.Pending || r.Link != "" {
		t.Fatalf("pending enroll: %+v %v", r, err)
	}
	if _, ok := confUsers(t, conf)[r.Name]; ok {
		t.Fatal("pending device written to server.conf")
	}
	if _, ok := fc.Users()[r.Name]; ok {
		t.Fatal("pending device live")
	}
	r2, _ := m.Enroll("Pixel", "device-id-0000000009", 0, true)
	if !r2.Pending || r2.Name != r.Name {
		t.Fatalf("pending again: %+v", r2)
	}
	if _, err := m.Enable(r.Name); err != nil {
		t.Fatal(err)
	}
	r3, err := m.Enroll("Pixel", "device-id-0000000009", 0, true)
	if err != nil || r3.Pending || r3.Link == "" || r3.Name != r.Name {
		t.Fatalf("after approval: %+v %v", r3, err)
	}
}

func TestLiveFailureIsWarning(t *testing.T) {
	m, fc, conf := setup(t)
	fc.Down = true
	warn, err := m.Add("offline", "", SourceManual)
	if err != nil {
		t.Fatal(err)
	}
	if warn == nil {
		t.Fatal("expected a warning when the control API fails")
	}
	if _, ok := confUsers(t, conf)["offline"]; !ok {
		t.Fatal("server.conf not written when the control API failed")
	}
}

func TestCleanLabel(t *testing.T) {
	long := strings.Repeat("é", 100)
	if got := cleanLabel(long); len([]rune(got)) != 60 || !strings.HasPrefix(long, got) {
		t.Fatalf("cleanLabel long: %q", got)
	}
	if got := cleanLabel(" a\tb\nc "); got != "abc" {
		t.Fatalf("cleanLabel controls: %q", got)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Điện thoại Lan": "dien-thoai-lan",
		"iPhone 15 Pro":  "iphone-15-pro",
		"   ":            "device",
		"手机":             "device",
		"Ống-Nước ĐẸP":   "ong-nuoc-dep",
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}
