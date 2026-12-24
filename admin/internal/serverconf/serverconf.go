// Package serverconf reads and edits the INI server.conf of mqvpn.
//
// Only the parts mqvpn-admin needs are interpreted: [Interface] Listen and
// Subnet, [TLS] Cert, [Auth] Key and the repeatable [Auth] User lines.
// Every other line is kept byte for byte, so an edit never loses comments
// or settings the admin does not know about.
package serverconf

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// User is one "User = NAME:KEY[:IP]" line of the [Auth] section.
type User struct {
	Name string
	Key  string
	IP   string // fixed IPv4 address, empty when the user takes one from the pool
}

// Line returns the value part of the User line.
func (u User) Line() string {
	if u.IP != "" {
		return u.Name + ":" + u.Key + ":" + u.IP
	}
	return u.Name + ":" + u.Key
}

// Config is a parsed server.conf.
type Config struct {
	Path    string
	lines   []string
	Listen  string // [Interface] Listen, e.g. 0.0.0.0:443
	Subnet  string // [Interface] Subnet, e.g. 10.0.0.0/24
	Cert    string // [TLS] Cert
	AuthKey string // [Auth] Key (global key), may be empty
	Control string // [Control] Listen, may be empty
	Users   []User
}

func splitKV(line string) (key, val string, ok bool) {
	s := strings.TrimSpace(line)
	if s == "" || s[0] == '#' || s[0] == ';' || s[0] == '[' {
		return "", "", false
	}
	i := strings.IndexByte(s, '=')
	if i < 0 {
		return "", "", false
	}
	return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
}

func sectionOf(line string) (string, bool) {
	s := strings.TrimSpace(line)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		return strings.ToLower(strings.TrimSpace(s[1 : len(s)-1])), true
	}
	return "", false
}

// ParseUser parses the value of a User line.
func ParseUser(v string) (User, error) {
	parts := strings.Split(v, ":")
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" {
		// mqvpn-server refuses such a line too. The key is left out of the
		// message: it ends up in logs and on the web page.
		return User{}, fmt.Errorf("bad User line for %q: it must be NAME:KEY or NAME:KEY:IP (a key cannot contain ':')", parts[0])
	}
	u := User{Name: parts[0], Key: parts[1]}
	if len(parts) == 3 {
		u.IP = parts[2]
	}
	return u, nil
}

// Parse parses server.conf content.
func Parse(path string, data []byte) (*Config, error) {
	c := &Config{Path: path}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	section := ""
	for sc.Scan() {
		line := sc.Text()
		c.lines = append(c.lines, line)
		if s, ok := sectionOf(line); ok {
			section = s
			continue
		}
		k, v, ok := splitKV(line)
		if !ok {
			continue
		}
		switch section + "." + strings.ToLower(k) {
		case "interface.listen":
			c.Listen = v
		case "interface.subnet":
			c.Subnet = v
		case "tls.cert":
			c.Cert = v
		case "auth.key":
			c.AuthKey = v
		case "control.listen":
			c.Control = v
		case "auth.user":
			u, err := ParseUser(v)
			if err != nil {
				return nil, err
			}
			c.Users = append(c.Users, u)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return c, nil
}

// Load reads and parses a server.conf file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, data)
}

// ListenPort returns the UDP port from [Interface] Listen.
func (c *Config) ListenPort() int {
	i := strings.LastIndexByte(c.Listen, ':')
	if i < 0 {
		return 443
	}
	p, err := strconv.Atoi(c.Listen[i+1:])
	if err != nil {
		return 443
	}
	return p
}

// User returns the user with that name.
func (c *Config) User(name string) (User, bool) {
	for _, u := range c.Users {
		if u.Name == name {
			return u, true
		}
	}
	return User{}, false
}

// SetUsers replaces every [Auth] User line with users, keeping all other lines.
// The new lines take the place of the first old User line, or follow the
// [Auth] header; an [Auth] section is added when there is none.
func (c *Config) SetUsers(users []User) {
	var out []string
	section := ""
	inserted := false
	authSeen := false
	newLines := func() []string {
		l := make([]string, 0, len(users))
		for _, u := range users {
			l = append(l, "User = "+u.Line())
		}
		return l
	}
	for i := 0; i < len(c.lines); i++ {
		line := c.lines[i]
		if s, ok := sectionOf(line); ok {
			section = s
			out = append(out, line)
			if s == "auth" {
				authSeen = true
				// Insert right after the header unless an existing User line comes later
				// in this section (then insert there to keep the original order).
				hasUser := false
				for j := i + 1; j < len(c.lines); j++ {
					if _, ok := sectionOf(c.lines[j]); ok {
						break
					}
					if k, _, ok := splitKV(c.lines[j]); ok && strings.EqualFold(k, "user") {
						hasUser = true
						break
					}
				}
				if !hasUser && !inserted {
					out = append(out, newLines()...)
					inserted = true
				}
			}
			continue
		}
		if k, _, ok := splitKV(line); ok && section == "auth" && strings.EqualFold(k, "user") {
			if !inserted {
				out = append(out, newLines()...)
				inserted = true
			}
			continue
		}
		out = append(out, line)
	}
	if !authSeen {
		out = append(out, "", "[Auth]")
		out = append(out, newLines()...)
	}
	c.lines = out
	c.Users = append([]User(nil), users...)
}

// SetControl makes sure [Control] Listen is set to addr (uncommenting the
// example lines of the generated file when present).
func (c *Config) SetControl(addr string) {
	var out []string
	section := ""
	done := false
	for _, line := range c.lines {
		t := strings.TrimSpace(line)
		if s, ok := sectionOf(line); ok {
			section = s
		}
		if !done && (t == "# [Control]" || t == "#[Control]") {
			out = append(out, "[Control]")
			section = "control"
			continue
		}
		if section == "control" && !done {
			if strings.HasPrefix(t, "#") && strings.Contains(strings.ToLower(t), "listen") && strings.Contains(t, "=") {
				out = append(out, "Listen = "+addr)
				done = true
				continue
			}
			if k, _, ok := splitKV(line); ok && strings.EqualFold(k, "listen") {
				out = append(out, "Listen = "+addr)
				done = true
				continue
			}
		}
		out = append(out, line)
	}
	if !done {
		hasSection := false
		for i, line := range out {
			if s, ok := sectionOf(line); ok && s == "control" {
				hasSection = true
				out = append(out[:i+1], append([]string{"Listen = " + addr}, out[i+1:]...)...)
				break
			}
		}
		if !hasSection {
			out = append(out, "", "[Control]", "Listen = "+addr)
		}
	}
	c.lines = out
	c.Control = addr
}

// DisableAuthKey comments out the [Auth] Key line (the global key that every
// client may use), adding note after it. It reports whether a line changed.
func (c *Config) DisableAuthKey(note string) bool {
	section := ""
	changed := false
	for i, line := range c.lines {
		if s, ok := sectionOf(line); ok {
			section = s
			continue
		}
		if k, _, ok := splitKV(line); ok && section == "auth" && strings.EqualFold(k, "key") {
			c.lines[i] = "# " + strings.TrimSpace(line)
			if note != "" {
				c.lines[i] += "   # " + note
			}
			changed = true
		}
	}
	if changed {
		c.AuthKey = ""
	}
	return changed
}

// Bytes returns the file content.
func (c *Config) Bytes() []byte {
	var b bytes.Buffer
	for _, l := range c.lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// WriteFile writes the config atomically (temp file + rename), mode 0600.
func WriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".server.conf.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Save writes the config back to its path.
func (c *Config) Save() error {
	return WriteFile(c.Path, c.Bytes())
}

// ErrSubnetFull is returned when no address is left.
var ErrSubnetFull = errors.New("no free address left in the VPN subnet")

// NextFreeIP returns the lowest address of the subnet that is not the
// network address, the server's own address (the first host), the broadcast
// address or in use.
func (c *Config) NextFreeIP(extraUsed ...string) (string, error) {
	pfx, err := netip.ParsePrefix(c.Subnet)
	if err != nil {
		return "", fmt.Errorf("bad Subnet %q: %w", c.Subnet, err)
	}
	pfx = pfx.Masked()
	if !pfx.Addr().Is4() {
		return "", fmt.Errorf("Subnet %q is not IPv4", c.Subnet)
	}
	used := map[netip.Addr]bool{}
	for _, u := range c.Users {
		if a, err := netip.ParseAddr(u.IP); err == nil {
			used[a] = true
		}
	}
	for _, s := range extraUsed {
		if a, err := netip.ParseAddr(s); err == nil {
			used[a] = true
		}
	}
	network := pfx.Addr()
	server := network.Next()
	bits := 32 - pfx.Bits()
	size := uint64(1) << bits
	a := server.Next()
	for i := uint64(2); i < size-1; i++ {
		if !used[a] && pfx.Contains(a) {
			return a.String(), nil
		}
		a = a.Next()
	}
	return "", ErrSubnetFull
}
