// Command mqvpn-admin is the web admin and device sign-in service for an
// mqvpn server.
package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/caddyserver/certmagic"
	"golang.org/x/term"

	"github.com/cwrd1031-blip/mqvpn/admin/internal/auditlog"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/backup"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/config"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/control"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/manager"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/monitor"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/serverconf"
	"github.com/cwrd1031-blip/mqvpn/admin/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const defaultConfig = "/etc/mqvpn-admin/config.json"

func usage() {
	fmt.Fprintf(os.Stderr, `mqvpn-admin %s — web admin and device sign-in for an mqvpn server

Usage:
  mqvpn-admin serve    [-config FILE]           run the web service
  mqvpn-admin passwd   [-config FILE] [-enroll] set the admin (or shared account) password
                                                 (reads it from stdin when not a terminal)
  mqvpn-admin check    [-config FILE]           check the config, server.conf and control API
  mqvpn-admin link     [-config FILE] NAME      print the connection link of NAME
  mqvpn-admin adopt-key [-config FILE]          turn the global [Auth] Key of server.conf into
                                                 the connection "master" (restart mqvpn-server after)
  mqvpn-admin version

Config file default: %s
`, version, defaultConfig)
}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", defaultConfig, "config file")
	enroll := fs.Bool("enroll", false, "passwd: set the shared account password")
	switch cmd {
	case "serve", "passwd", "check", "link", "adopt-key":
		fs.Parse(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println(version)
		return
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(*cfgPath)
	case "passwd":
		err = passwd(*cfgPath, *enroll)
	case "check":
		err = check(*cfgPath)
	case "adopt-key":
		err = adoptKey(*cfgPath)
	case "link":
		if fs.NArg() != 1 {
			usage()
			os.Exit(2)
		}
		err = printLink(*cfgPath, fs.Arg(0))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func readPassword(prompt string) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func passwd(path string, enroll bool) error {
	if _, err := config.Load(path); err != nil {
		return err
	}
	who := "admin"
	min := 10
	if enroll {
		who, min = "shared account", 8
	}
	pw, err := readPassword("New " + who + " password: ")
	if err != nil {
		return err
	}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		pw2, err := readPassword("Again: ")
		if err != nil {
			return err
		}
		if pw != pw2 {
			return errors.New("the passwords are different")
		}
	}
	if len(pw) < min {
		return fmt.Errorf("the password needs at least %d characters", min)
	}
	h, err := web.HashPassword(pw)
	if err != nil {
		return err
	}
	// Load only now: the web page may have saved settings during the prompt.
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	cfg.Lock()
	if enroll {
		cfg.EnrollHash = h
	} else {
		cfg.AdminHash = h
	}
	err = cfg.Save()
	cfg.Unlock()
	if err == nil {
		fmt.Fprintln(os.Stderr, "Password saved. It works at once, no restart is needed.")
	}
	return err
}

func check(path string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	fmt.Println("config:       ok", path)
	conf, err := serverconf.Load(cfg.ServerConf)
	if err != nil {
		return err
	}
	fmt.Printf("server.conf:  ok %s (listen %s, subnet %s, %d users)\n", cfg.ServerConf, conf.Listen, conf.Subnet, len(conf.Users))
	if conf.Control == "" {
		fmt.Println("warning: server.conf has no [Control] Listen: the admin cannot change the running server")
	}
	users, err := control.New(cfg.ControlAddr).ListUsers()
	if err != nil {
		return err
	}
	fmt.Printf("control API:  ok %s (%d users live)\n", cfg.ControlAddr, len(users))
	if cfg.AdminHash == "" {
		fmt.Println("warning: no admin password yet: run mqvpn-admin passwd")
	}
	if cfg.Host == "" {
		fmt.Println("warning: host is empty: links cannot be built")
	}
	return nil
}

// adoptKey turns the global [Auth] Key of server.conf into the connection
// "master", so that every client needs its own key and disabling or removing a
// connection really locks it out. Clients that use the old key keep working:
// it is now the key of "master". mqvpn-server must be restarted afterwards;
// the output is "moved" when server.conf changed, "unchanged" otherwise.
func adoptKey(path string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	conf, err := serverconf.Load(cfg.ServerConf)
	if err != nil {
		return err
	}
	if conf.AuthKey == "" {
		fmt.Println("unchanged")
		return nil
	}
	note := "replaced by a User line; see mqvpn-admin"
	owner := ""
	for _, u := range conf.Users {
		if u.Key == conf.AuthKey {
			owner = u.Name
		}
	}
	if owner == "" {
		// Disabled and waiting devices are only in state.json: keep clear of
		// their names and addresses too.
		var st struct {
			Devices map[string]struct {
				IP string `json:"ip"`
			} `json:"devices"`
		}
		if b, err := os.ReadFile(filepath.Join(cfg.DataDir, "state.json")); err == nil {
			if err := json.Unmarshal(b, &st); err != nil {
				return fmt.Errorf("state.json: %w", err)
			}
		}
		var reserved []string
		for _, d := range st.Devices {
			if d.IP != "" {
				reserved = append(reserved, d.IP)
			}
		}
		name := "master"
		for i := 2; ; i++ {
			_, inConf := conf.User(name)
			_, inState := st.Devices[name]
			if !inConf && !inState {
				break
			}
			name = fmt.Sprintf("master-%d", i)
		}
		ip, err := conf.NextFreeIP(reserved...)
		if err != nil {
			return err
		}
		conf.SetUsers(append(conf.Users, serverconf.User{Name: name, Key: conf.AuthKey, IP: ip}))
		note = "now the key of the connection " + name
	}
	conf.DisableAuthKey(note)
	old, err := os.ReadFile(cfg.ServerConf)
	if err != nil {
		return err
	}
	if err := serverconf.WriteFile(cfg.ServerConf+".before-adopt-key", old); err != nil {
		return err
	}
	if err := conf.Save(); err != nil {
		return err
	}
	fmt.Println("moved")
	return nil
}

func linkHost(cfg *config.Config) func(conf *serverconf.Config) (string, int) {
	return func(conf *serverconf.Config) (string, int) {
		cfg.Lock()
		defer cfg.Unlock()
		port := cfg.VPNPort
		if port == 0 {
			port = conf.ListenPort()
		}
		return cfg.Host, port
	}
}

func printLink(path, name string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	m, err := manager.New(cfg.ServerConf, cfg.DataDir, control.New(cfg.ControlAddr), nil)
	if err != nil {
		return err
	}
	m.LinkHost = linkHost(cfg)
	l, err := m.Link(name)
	if err != nil {
		return err
	}
	fmt.Println(l)
	return nil
}

func serve(path string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if cfg.AdminHash == "" {
		return errors.New("no admin password: run `mqvpn-admin passwd` first")
	}
	ctl := control.New(cfg.ControlAddr)
	bk := &backup.Store{Dir: filepath.Join(cfg.DataDir, "backups"), Keep: 20, Files: map[string]string{
		"server.conf": cfg.ServerConf,
		"config.json": path,
		"state.json":  filepath.Join(cfg.DataDir, "state.json"),
	}}
	mgr, err := manager.New(cfg.ServerConf, cfg.DataDir, ctl, bk)
	if err != nil {
		return err
	}
	mgr.LinkHost = linkHost(cfg)
	alog, err := auditlog.Open(filepath.Join(cfg.DataDir, "log"), 90, func(e auditlog.Event) {
		log.Printf("event %s target=%q actor=%s ip=%s %s", e.Action, e.Target, e.Actor, e.IP, e.Detail)
	})
	if err != nil {
		return err
	}
	mon := monitor.New(ctl, 5*time.Second)
	mon.OnSeen = mgr.Touch
	mon.OnChange = func(conn, disc []control.ClientStatus) {
		for _, c := range conn {
			alog.Add(auditlog.Event{Actor: "system", IP: hostOf(c.Endpoint), Action: "connect", Target: c.User,
				Detail: fmt.Sprintf("vpn ip %s, %d paths", c.VPNIP, c.NPaths)})
		}
		for _, c := range disc {
			alog.Add(auditlog.Event{Actor: "system", IP: hostOf(c.Endpoint), Action: "disconnect", Target: c.User,
				Detail: fmt.Sprintf("after %s, %d bytes sent, %d received", (time.Duration(c.ConnectedSec) * time.Second).String(), c.BytesTx, c.BytesRx)})
		}
	}
	stop := make(chan struct{})
	go mon.Run(stop)
	go func() {
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				alog.Prune()
			}
		}
	}()

	srv, err := web.New(&web.Server{Cfg: cfg, Mgr: mgr, Mon: mon, Log: alog, Backups: bk, Version: version,
		OnRestore: func() error {
			// config.json may have changed too: reload the fields the pages use.
			if nc, err := config.Load(path); err == nil {
				cfg.Lock()
				cfg.Host, cfg.VPNPort = nc.Host, nc.VPNPort
				cfg.AdminHash, cfg.EnrollHash, cfg.EnrollUser = nc.AdminHash, nc.EnrollHash, nc.EnrollUser
				cfg.EnrollEnabled, cfg.EnrollPerDay, cfg.RequireApproval = nc.EnrollEnabled, nc.EnrollPerDay, nc.RequireApproval
				cfg.AdminVPNOnly = nc.AdminVPNOnly
				cfg.Unlock()
			}
			return mgr.Reload()
		}})
	if err != nil {
		return err
	}
	if err := mgr.Reload(); err != nil {
		log.Printf("warning: could not sync users with the running server: %v", err)
	}
	alog.Add(auditlog.Event{Actor: "system", Action: "start", Detail: "mqvpn-admin " + version})

	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(filteredWriter{}, "", 0),
	}
	errc := make(chan error, 2)
	switch cfg.TLSMode {
	case config.TLSProxy:
		log.Printf("mqvpn-admin %s: HTTP on %s (behind a proxy), base path %s", version, cfg.Listen, cfg.BasePath)
		go func() { errc <- hs.ListenAndServe() }()
	default:
		tlsCfg, err := tlsConfig(cfg, errc)
		if err != nil {
			return err
		}
		hs.TLSConfig = tlsCfg
		ln, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			return err
		}
		log.Printf("mqvpn-admin %s: HTTPS on %s (%s, host %s), base path %s", version, cfg.Listen, cfg.TLSMode, cfg.Host, cfg.BasePath)
		go func() { errc <- hs.Serve(tls.NewListener(ln, tlsCfg)) }()
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err = <-errc:
	case s := <-sig:
		log.Printf("stopping (%v)", s)
	}
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hs.Shutdown(ctx)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func hostOf(endpoint string) string {
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		return h
	}
	return endpoint
}

// filteredWriter drops the TLS handshake noise of scanners from the log.
type filteredWriter struct{}

func (filteredWriter) Write(p []byte) (int, error) {
	s := string(p)
	if strings.Contains(s, "TLS handshake error") {
		return len(p), nil
	}
	log.Print(strings.TrimRight(s, "\n"))
	return len(p), nil
}

// selfSigned makes (or loads) a self-signed certificate in dataDir.
func selfSigned(dataDir, host string) (tls.Certificate, error) {
	crt := filepath.Join(dataDir, "selfsigned.crt")
	key := filepath.Join(dataDir, "selfsigned.key")
	if c, err := tls.LoadX509KeyPair(crt, key); err == nil {
		if leaf, err := x509.ParseCertificate(c.Certificate[0]); err == nil && time.Now().Before(leaf.NotAfter.Add(-30*24*time.Hour)) &&
			certHasHost(leaf, host) {
			return c, nil
		}
	}
	pk, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "mqvpn-admin"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(2, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if host != "" {
		if a, err := netip.ParseAddr(host); err == nil {
			tpl.IPAddresses = []net.IP{a.AsSlice()}
		} else {
			tpl.DNSNames = []string{host}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &pk.PublicKey, pk)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb, err := x509.MarshalECPrivateKey(pk)
	if err != nil {
		return tls.Certificate{}, err
	}
	os.MkdirAll(dataDir, 0o700)
	if err := os.WriteFile(crt, pemBlock("CERTIFICATE", der), 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := os.WriteFile(key, pemBlock("EC PRIVATE KEY", kb), 0o600); err != nil {
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(crt, key)
}

func certHasHost(c *x509.Certificate, host string) bool {
	if host == "" {
		return true
	}
	if a, err := netip.ParseAddr(host); err == nil {
		for _, ip := range c.IPAddresses {
			if b, ok := netip.AddrFromSlice(ip); ok && b.Unmap() == a.Unmap() {
				return true
			}
		}
		return false
	}
	for _, d := range c.DNSNames {
		if strings.EqualFold(d, host) {
			return true
		}
	}
	return false
}

// tlsConfig returns the TLS config: Let's Encrypt (certmagic) in auto mode
// with the self-signed certificate as fallback until a real one is there.
func tlsConfig(cfg *config.Config, errc chan<- error) (*tls.Config, error) {
	self, err := selfSigned(cfg.DataDir, cfg.Host)
	if err != nil {
		return nil, err
	}
	if cfg.TLSMode == config.TLSSelf || cfg.Host == "" {
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{self}}, nil
	}
	certmagic.DefaultACME.Agreed = true
	certmagic.DefaultACME.Email = cfg.ACMEEmail
	certmagic.DefaultACME.CA = certmagic.LetsEncryptProductionCA
	if v := os.Getenv("MQVPN_ADMIN_ACME_CA"); v != "" { // for tests against a staging CA
		certmagic.DefaultACME.CA = v
	}
	isIP := false
	if _, err := netip.ParseAddr(cfg.Host); err == nil {
		isIP = true
		// Let's Encrypt issues IP address certificates only with the short-lived profile.
		certmagic.DefaultACME.Profile = "shortlived"
	}
	// HTTP-01 needs port 80; TLS-ALPN-01 works when the web port is reached as 443.
	certmagic.DefaultACME.DisableHTTPChallenge = true
	if ln, err := net.Listen("tcp", ":80"); err == nil {
		ln.Close()
		certmagic.DefaultACME.DisableHTTPChallenge = false
		certmagic.DefaultACME.AltHTTPPort = 80
	}
	certmagic.Default.Storage = &certmagic.FileStorage{Path: filepath.Join(cfg.DataDir, "certmagic")}
	magic := certmagic.NewDefault()
	tc := magic.TLSConfig()
	tc.NextProtos = append([]string{"h2", "http/1.1"}, tc.NextProtos...)
	tc.MinVersion = tls.VersionTLS12
	host := cfg.Host
	inner := tc.GetCertificate
	tc.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		// A client that connects by IP sends no SNI: serve the certificate of Host.
		if hello.ServerName == "" {
			hello.ServerName = host
		}
		c, err := inner(hello)
		if err != nil || c == nil {
			return &self, nil
		}
		return c, nil
	}
	if !certmagic.DefaultACME.DisableHTTPChallenge {
		go func() {
			srv := &http.Server{Addr: ":80", ReadHeaderTimeout: 10 * time.Second,
				Handler: certmagic.DefaultACME.HTTPChallengeHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					target := "https://" + host + r.URL.RequestURI()
					if _, p, err := net.SplitHostPort(cfg.Listen); err == nil && p != "443" {
						target = "https://" + net.JoinHostPort(host, p) + r.URL.RequestURI()
					}
					http.Redirect(w, r, target, http.StatusMovedPermanently)
				}))}
			if err := srv.ListenAndServe(); err != nil {
				log.Printf("port 80 (ACME HTTP challenge / redirect): %v", err)
			}
		}()
	}
	go func() {
		// Get the certificate in the background; until then the self-signed one is served.
		ctx := context.Background()
		for i := 0; ; i++ {
			err := magic.ManageSync(ctx, []string{host})
			if err == nil {
				log.Printf("HTTPS certificate for %s is managed by Let's Encrypt (ip=%v)", host, isIP)
				return
			}
			log.Printf("Let's Encrypt for %s failed (attempt %d): %v; serving the self-signed certificate", host, i+1, err)
			time.Sleep(time.Duration(min(60, 5*(i+1))) * time.Minute)
		}
	}()
	_ = errc
	return tc, nil
}

func pemBlock(typ string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}
