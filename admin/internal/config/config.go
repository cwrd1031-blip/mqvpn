// Package config holds the mqvpn-admin settings file (/etc/mqvpn-admin/config.json).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// TLS modes.
const (
	TLSAuto  = "auto"  // Let's Encrypt for Host (domain or IP), self-signed until it works
	TLSSelf  = "self"  // self-signed only
	TLSProxy = "proxy" // plain HTTP behind a reverse proxy that does HTTPS
)

// Config is the settings file. Fields changed in the web Settings page are
// written back to the same file.
type Config struct {
	// Network
	Listen       string `json:"listen"`         // web listen address, e.g. ":443" or "127.0.0.1:8088"
	Host         string `json:"host"`           // public IP or domain used in links and for HTTPS
	VPNPort      int    `json:"vpn_port"`       // public VPN port put in links (0 = from server.conf)
	TLSMode      string `json:"tls_mode"`       // auto | self | proxy
	ACMEEmail    string `json:"acme_email"`     // optional
	BasePath     string `json:"base_path"`      // "/" or e.g. "/vpn"
	AdminVPNOnly bool   `json:"admin_vpn_only"` // admin pages only from the VPN subnet and loopback
	TrustProxy   bool   `json:"trust_proxy"`    // take the client IP from X-Forwarded-For (proxy mode)

	// mqvpn server
	ServerConf  string `json:"server_conf"`  // /etc/mqvpn/server.conf
	ControlAddr string `json:"control_addr"` // 127.0.0.1:9090
	DataDir     string `json:"data_dir"`     // /var/lib/mqvpn-admin

	// Accounts
	AdminUser string `json:"admin_user"`
	AdminHash string `json:"admin_hash"` // bcrypt

	EnrollEnabled   bool   `json:"enroll_enabled"`
	EnrollUser      string `json:"enroll_user"`
	EnrollHash      string `json:"enroll_hash"` // bcrypt
	EnrollPerDay    int    `json:"enroll_per_day"`
	RequireApproval bool   `json:"require_approval"`

	path string
	mu   sync.Mutex
}

// Defaults returns a config with default values.
func Defaults() *Config {
	return &Config{
		Listen:        ":443",
		TLSMode:       TLSAuto,
		BasePath:      "/",
		ServerConf:    "/etc/mqvpn/server.conf",
		ControlAddr:   "127.0.0.1:9090",
		DataDir:       "/var/lib/mqvpn-admin",
		AdminUser:     "admin",
		EnrollEnabled: true,
		EnrollUser:    "user",
		EnrollPerDay:  10,
	}
}

// Load reads path; missing fields keep their defaults.
func Load(path string) (*Config, error) {
	c := Defaults()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.path = path
	c.BasePath = NormBase(c.BasePath)
	return c, c.Validate()
}

// NormBase turns "", "vpn", "/vpn/" into "/" or "/vpn".
func NormBase(b string) string {
	b = strings.Trim(strings.TrimSpace(b), "/")
	if b == "" {
		return "/"
	}
	return "/" + b
}

// Validate checks the settings that would stop the service.
func (c *Config) Validate() error {
	switch c.TLSMode {
	case TLSAuto, TLSSelf, TLSProxy:
	default:
		return fmt.Errorf("tls_mode must be auto, self or proxy, not %q", c.TLSMode)
	}
	if c.Listen == "" {
		return errors.New("listen is empty")
	}
	if c.ServerConf == "" || c.ControlAddr == "" || c.DataDir == "" {
		return errors.New("server_conf, control_addr and data_dir are required")
	}
	if c.VPNPort < 0 || c.VPNPort > 65535 {
		return errors.New("vpn_port must be 0-65535")
	}
	if c.EnrollPerDay < 0 {
		return errors.New("enroll_per_day must be 0 or more")
	}
	return nil
}

// Path returns the file the config was loaded from.
func (c *Config) Path() string { return c.path }

// SetPath sets the file Save writes to.
func (c *Config) SetPath(p string) { c.path = p }

// Lock/Unlock guard fields changed at runtime.
func (c *Config) Lock()   { c.mu.Lock() }
func (c *Config) Unlock() { c.mu.Unlock() }

// ReloadHashes takes over the password hashes of the file, which
// `mqvpn-admin passwd` may have changed while the service runs. When the file
// cannot be read the current hashes stay. The caller holds the lock.
func (c *Config) ReloadHashes() (adminChanged bool) {
	data, err := os.ReadFile(c.path)
	if err != nil {
		return false
	}
	var f struct {
		AdminHash  string `json:"admin_hash"`
		EnrollHash string `json:"enroll_hash"`
	}
	if json.Unmarshal(data, &f) != nil {
		return false
	}
	if f.EnrollHash != "" {
		c.EnrollHash = f.EnrollHash
	}
	if f.AdminHash != "" && f.AdminHash != c.AdminHash {
		c.AdminHash = f.AdminHash
		return true
	}
	return false
}

// Save writes the config atomically with mode 0600. The caller holds the lock.
func (c *Config) Save() error {
	if c.path == "" {
		return errors.New("config has no path")
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(c.path), ".config.json.*")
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
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}
