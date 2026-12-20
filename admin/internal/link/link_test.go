package link

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormat(t *testing.T) {
	got, err := Format("vpn.example.com", 443, "a/b=", "PIN_x-1")
	if err != nil {
		t.Fatal(err)
	}
	want := "mqvpn://vpn.example.com:443?key=a%2Fb%3D&pin=PIN_x-1"
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	got, _ = Format("2001:db8::1", 10443, "k", "")
	if got != "mqvpn://[2001:db8::1]:10443?key=k" {
		t.Fatalf("v6: %s", got)
	}
	if _, err := Format("", 443, "k", ""); err == nil {
		t.Fatal("empty host accepted")
	}
}

// TestMatchesMqvpnShowLink compares with the real binary when it is installed.
func TestMatchesMqvpnShowLink(t *testing.T) {
	bin, err := exec.LookPath("mqvpn")
	if err != nil {
		t.Skip("mqvpn not installed")
	}
	dir := t.TempDir()
	crt := filepath.Join(dir, "server.crt")
	key := filepath.Join(dir, "server.key")
	if out, err := exec.Command("openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt",
		"ec_paramgen_curve:prime256v1", "-keyout", key, "-out", crt, "-days", "1", "-nodes",
		"-subj", "/CN=mqvpn").CombinedOutput(); err != nil {
		t.Skipf("openssl: %v %s", err, out)
	}
	conf := filepath.Join(dir, "server.conf")
	os.WriteFile(conf, []byte("[Interface]\nListen = 0.0.0.0:443\nSubnet = 10.0.0.0/24\n[TLS]\nCert = "+crt+
		"\nKey = "+key+"\n[Auth]\nUser = alice:k+y/=1:10.0.0.10\n"), 0o600)
	out, err := exec.Command(bin, "--show-link", "--config", conf, "--link-user", "alice",
		"--host", "203.0.113.5:8443").Output()
	if err != nil {
		t.Fatalf("mqvpn --show-link: %v", err)
	}
	want := strings.TrimSpace(string(out))
	pin, self, err := CertPin(crt)
	if err != nil || !self {
		t.Fatalf("pin: %v self=%v", err, self)
	}
	got, _ := Format("203.0.113.5", 8443, "k+y/=1", pin)
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
