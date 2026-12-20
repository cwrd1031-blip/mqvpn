// Package control talks to the mqvpn server control API (one JSON request
// per TCP connection, see docs/control-api.md).
package control

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// Client is a control API client.
type Client struct {
	Addr    string
	Timeout time.Duration
}

// New returns a client for addr (host:port).
func New(addr string) *Client {
	return &Client{Addr: addr, Timeout: 4 * time.Second}
}

type reply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// Do sends one request and decodes the reply into out (may be nil).
func (c *Client) Do(req any, out any) error {
	conn, err := net.DialTimeout("tcp", c.Addr, c.Timeout)
	if err != nil {
		return fmt.Errorf("control API unreachable: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(c.Timeout))
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if _, err := conn.Write(b); err != nil {
		return err
	}
	r := bufio.NewReaderSize(conn, 64*1024)
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return fmt.Errorf("control API: no reply: %w", err)
	}
	var base reply
	if err := json.Unmarshal(line, &base); err != nil {
		return fmt.Errorf("control API: bad reply: %w", err)
	}
	if !base.OK {
		if base.Error == "" {
			base.Error = "unknown error"
		}
		return errors.New("control API: " + base.Error)
	}
	if out != nil {
		return json.Unmarshal(line, out)
	}
	return nil
}

// AddUser adds a user or updates its key/address.
func (c *Client) AddUser(name, key, ip string) error {
	req := map[string]string{"cmd": "add_user", "name": name, "key": key}
	if ip != "" {
		req["ip"] = ip
	}
	return c.Do(req, nil)
}

// RemoveUser removes a user; "user not found" is not an error.
func (c *Client) RemoveUser(name string) error {
	err := c.Do(map[string]string{"cmd": "remove_user", "name": name}, nil)
	if err != nil && err.Error() == "control API: user not found" {
		return nil
	}
	return err
}

// ListUsers returns the registered user names.
func (c *Client) ListUsers() ([]string, error) {
	var out struct {
		Users []string `json:"users"`
	}
	err := c.Do(map[string]string{"cmd": "list_users"}, &out)
	return out.Users, err
}

// Path is one QUIC path of a client.
type Path struct {
	PathID     uint64 `json:"path_id"`
	SRTTms     uint64 `json:"srtt_ms"`
	MinRTTms   uint64 `json:"min_rtt_ms"`
	Cwnd       uint64 `json:"cwnd"`
	InFlight   uint64 `json:"in_flight"`
	BytesTx    uint64 `json:"bytes_tx"`
	BytesRx    uint64 `json:"bytes_rx"`
	PktSent    uint64 `json:"pkt_sent"`
	PktRecv    uint64 `json:"pkt_recv"`
	PktLost    uint64 `json:"pkt_lost"`
	StateLabel string `json:"state_label"`
}

// Client is one connected client in get_status.
type ClientStatus struct {
	User         string `json:"user"`
	Endpoint     string `json:"endpoint"`
	VPNIP        string `json:"vpn_ip"`
	Scheduler    string `json:"scheduler"`
	ConnectedSec uint64 `json:"connected_sec"`
	BytesTx      uint64 `json:"bytes_tx"`
	BytesRx      uint64 `json:"bytes_rx"`
	NPaths       int    `json:"n_paths"`
	Paths        []Path `json:"paths"`
}

// Status is the get_status reply.
type Status struct {
	NClients int            `json:"n_clients"`
	Clients  []ClientStatus `json:"clients"`
}

// GetStatus returns per-client detail.
func (c *Client) GetStatus() (*Status, error) {
	var s Status
	if err := c.Do(map[string]string{"cmd": "get_status"}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Stats is the get_stats reply (the fields mqvpn-admin shows).
type Stats struct {
	NClients   int    `json:"n_clients"`
	BytesTx    uint64 `json:"bytes_tx"`
	BytesRx    uint64 `json:"bytes_rx"`
	DgramSent  uint64 `json:"dgram_sent"`
	DgramRecv  uint64 `json:"dgram_recv"`
	DgramLost  uint64 `json:"dgram_lost"`
	DgramAcked uint64 `json:"dgram_acked"`
	UptimeSec  uint64 `json:"uptime_sec"`
}

// GetStats returns server-wide counters.
func (c *Client) GetStats() (*Stats, error) {
	var s Stats
	if err := c.Do(map[string]string{"cmd": "get_stats"}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// BuildInfo is the get_build_info reply.
type BuildInfo struct {
	Version string `json:"version"`
}

// GetBuildInfo returns the server version.
func (c *Client) GetBuildInfo() (*BuildInfo, error) {
	var b BuildInfo
	if err := c.Do(map[string]string{"cmd": "get_build_info"}, &b); err != nil {
		return nil, err
	}
	return &b, nil
}
