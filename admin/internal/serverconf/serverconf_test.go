package serverconf

import (
	"strings"
	"testing"
)

const sample = `[Interface]
Listen = 0.0.0.0:443
Subnet = 10.0.0.0/24
TunName = mqvpn0

[TLS]
Cert = /etc/mqvpn/server.crt
Key = /etc/mqvpn/server.key

[Auth]
Key = GLOBALKEY
# keep this comment
User = master:mk:10.0.0.11
MaxClients = 64

[Multipath]
Scheduler = wlb

# [Control]
# Listen = 127.0.0.1:9090
`

func TestParseAndEdit(t *testing.T) {
	c, err := Parse("x", []byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "0.0.0.0:443" || c.Subnet != "10.0.0.0/24" || c.AuthKey != "GLOBALKEY" || c.ListenPort() != 443 {
		t.Fatalf("parse: %+v", c)
	}
	if len(c.Users) != 1 || c.Users[0].IP != "10.0.0.11" {
		t.Fatalf("users: %+v", c.Users)
	}
	ip, err := c.NextFreeIP()
	if err != nil || ip != "10.0.0.2" {
		t.Fatalf("next ip %s %v", ip, err)
	}
	ip, _ = c.NextFreeIP("10.0.0.2", "10.0.0.3")
	if ip != "10.0.0.4" {
		t.Fatalf("next ip with extra %s", ip)
	}
	c.SetUsers(append(c.Users, User{Name: "bob", Key: "bk", IP: "10.0.0.12"}))
	c.SetControl("127.0.0.1:9090")
	out := string(c.Bytes())
	if !strings.Contains(out, "User = master:mk:10.0.0.11\nUser = bob:bk:10.0.0.12\nMaxClients = 64") {
		t.Fatalf("users not in place:\n%s", out)
	}
	if !strings.Contains(out, "# keep this comment") || !strings.Contains(out, "[Control]\nListen = 127.0.0.1:9090") {
		t.Fatalf("lost lines:\n%s", out)
	}
	c2, err := Parse("x", []byte(out))
	if err != nil || len(c2.Users) != 2 || c2.Control != "127.0.0.1:9090" {
		t.Fatalf("reparse %+v %v", c2, err)
	}
	c2.SetUsers(nil)
	if strings.Contains(string(c2.Bytes()), "User =") {
		t.Fatal("users not removed")
	}
	c2.SetUsers([]User{{Name: "x", Key: "y"}})
	if !strings.Contains(string(c2.Bytes()), "[Auth]\nUser = x:y\n") {
		t.Fatalf("insert after header:\n%s", c2.Bytes())
	}
}

func TestNoAuthSection(t *testing.T) {
	c, _ := Parse("x", []byte("[Interface]\nSubnet = 10.1.0.0/30\n"))
	c.SetUsers([]User{{Name: "a", Key: "b"}})
	if !strings.Contains(string(c.Bytes()), "[Auth]\nUser = a:b") {
		t.Fatal(string(c.Bytes()))
	}
	if ip, err := c.NextFreeIP(); err != nil || ip != "10.1.0.2" {
		t.Fatal(ip, err)
	}
	if _, err := c.NextFreeIP("10.1.0.2"); err != ErrSubnetFull {
		t.Fatal("expected full")
	}
}
