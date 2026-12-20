// Package monitor polls get_status/get_stats, keeps a short history for
// per-minute rates and reports connects and disconnects.
package monitor

import (
	"sort"
	"sync"
	"time"

	"github.com/cwrd1031-blip/mqvpn/admin/internal/control"
)

const window = 60 * time.Second

type sample struct {
	t       time.Time
	clients map[string]control.ClientStatus
	stats   *control.Stats
}

// PathView is one path with derived figures.
type PathView struct {
	ID         uint64  `json:"id"`
	State      string  `json:"state"`
	SRTTms     uint64  `json:"srtt_ms"`
	MinRTTms   uint64  `json:"min_rtt_ms"`
	Bytes      uint64  `json:"bytes"`
	Share      float64 `json:"share"`       // % of this client's bytes since connect
	Loss       float64 `json:"loss"`        // % since connect
	LossRecent float64 `json:"loss_recent"` // % over the last minute, -1 if unknown
	RateBps    float64 `json:"rate_bps"`    // bytes/s over the last minute
	PktSent    uint64  `json:"pkt_sent"`
	PktLost    uint64  `json:"pkt_lost"`
}

// ClientView is one connected device.
type ClientView struct {
	User         string     `json:"user"`
	Endpoint     string     `json:"endpoint"`
	VPNIP        string     `json:"vpn_ip"`
	ConnectedSec uint64     `json:"connected_sec"`
	BytesTx      uint64     `json:"bytes_tx"`
	BytesRx      uint64     `json:"bytes_rx"`
	RateTxBps    float64    `json:"rate_tx_bps"`
	RateRxBps    float64    `json:"rate_rx_bps"`
	ActivePaths  int        `json:"active_paths"`
	Loss         float64    `json:"loss"`
	LossRecent   float64    `json:"loss_recent"`
	Paths        []PathView `json:"paths"`
}

// View is what the Status page shows.
type View struct {
	OK         bool         `json:"ok"`
	Error      string       `json:"error,omitempty"`
	Updated    time.Time    `json:"updated"`
	Version    string       `json:"version"`
	UptimeSec  uint64       `json:"uptime_sec"`
	NClients   int          `json:"n_clients"`
	BytesTx    uint64       `json:"bytes_tx"`
	BytesRx    uint64       `json:"bytes_rx"`
	ServerLoss float64      `json:"server_loss"`
	Clients    []ClientView `json:"clients"`
}

// Monitor polls the control API.
type Monitor struct {
	ctl      *control.Client
	interval time.Duration
	mu       sync.Mutex
	hist     []sample
	view     View
	version  string
	online   map[string]string // user -> endpoint
	// OnChange is called with users that connected and disconnected.
	OnChange func(connected, disconnected []control.ClientStatus)
	// OnSeen is called with the users online at each poll.
	OnSeen func(users []string)
}

// New creates a monitor.
func New(ctl *control.Client, interval time.Duration) *Monitor {
	return &Monitor{ctl: ctl, interval: interval, online: map[string]string{}}
}

// Run polls until stop is closed.
func (m *Monitor) Run(stop <-chan struct{}) {
	t := time.NewTicker(m.interval)
	defer t.Stop()
	m.Poll()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			m.Poll()
		}
	}
}

func pct(a, b uint64) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) * 100 / float64(b)
}

// Poll takes one sample.
func (m *Monitor) Poll() {
	now := time.Now().UTC()
	st, err := m.ctl.GetStatus()
	var stats *control.Stats
	if err == nil {
		stats, err = m.ctl.GetStats()
	}
	m.mu.Lock()
	if err != nil {
		m.view = View{OK: false, Error: err.Error(), Updated: now}
		m.mu.Unlock()
		return
	}
	if m.version == "" {
		if bi, err := m.ctl.GetBuildInfo(); err == nil {
			m.version = bi.Version
		}
	}
	s := sample{t: now, clients: map[string]control.ClientStatus{}, stats: stats}
	for _, c := range st.Clients {
		s.clients[c.User+"|"+c.Endpoint] = c
	}
	m.hist = append(m.hist, s)
	for len(m.hist) > 1 && now.Sub(m.hist[0].t) > window+m.interval {
		m.hist = m.hist[1:]
	}
	v := View{OK: true, Updated: now, Version: m.version, UptimeSec: stats.UptimeSec,
		NClients: stats.NClients, BytesTx: stats.BytesTx, BytesRx: stats.BytesRx,
		ServerLoss: pct(stats.DgramLost, stats.DgramSent)}
	var seen []string
	newOnline := map[string]string{}
	var connected, disconnected []control.ClientStatus
	for _, c := range st.Clients {
		seen = append(seen, c.User)
		newOnline[c.User+"|"+c.Endpoint] = c.User
		cv := ClientView{User: c.User, Endpoint: c.Endpoint, VPNIP: c.VPNIP, ConnectedSec: c.ConnectedSec,
			BytesTx: c.BytesTx, BytesRx: c.BytesRx, LossRecent: -1}
		// The oldest sample of the window that already had this client.
		var prev control.ClientStatus
		hasPrev, dt := false, 0.0
		for _, h := range m.hist[:len(m.hist)-1] {
			if pc, ok := h.clients[c.User+"|"+c.Endpoint]; ok {
				prev, hasPrev, dt = pc, true, now.Sub(h.t).Seconds()
				break
			}
		}
		if hasPrev && dt > 0 && c.BytesTx >= prev.BytesTx && c.BytesRx >= prev.BytesRx {
			cv.RateTxBps = float64(c.BytesTx-prev.BytesTx) / dt
			cv.RateRxBps = float64(c.BytesRx-prev.BytesRx) / dt
		}
		var total, sent, lost, dsent, dlost uint64
		for _, p := range c.Paths {
			total += p.BytesTx + p.BytesRx
		}
		for _, p := range c.Paths {
			pv := PathView{ID: p.PathID, State: p.StateLabel, SRTTms: p.SRTTms, MinRTTms: p.MinRTTms,
				Bytes: p.BytesTx + p.BytesRx, Share: pct(p.BytesTx+p.BytesRx, total),
				Loss: pct(p.PktLost, p.PktSent), LossRecent: -1, PktSent: p.PktSent, PktLost: p.PktLost}
			if p.StateLabel == "active" {
				cv.ActivePaths++
			}
			sent += p.PktSent
			lost += p.PktLost
			if hasPrev {
				for _, pp := range prev.Paths {
					if pp.PathID == p.PathID && p.PktSent >= pp.PktSent && p.PktLost >= pp.PktLost {
						ds, dl := p.PktSent-pp.PktSent, p.PktLost-pp.PktLost
						dsent += ds
						dlost += dl
						if ds > 0 {
							pv.LossRecent = pct(dl, ds)
						}
						if dt > 0 && p.BytesTx+p.BytesRx >= pp.BytesTx+pp.BytesRx {
							pv.RateBps = float64(p.BytesTx+p.BytesRx-pp.BytesTx-pp.BytesRx) / dt
						}
					}
				}
			}
			cv.Paths = append(cv.Paths, pv)
		}
		cv.Loss = pct(lost, sent)
		if dsent > 0 {
			cv.LossRecent = pct(dlost, dsent)
		}
		sort.Slice(cv.Paths, func(i, j int) bool { return cv.Paths[i].ID < cv.Paths[j].ID })
		v.Clients = append(v.Clients, cv)
		if _, was := m.online[c.User+"|"+c.Endpoint]; !was {
			connected = append(connected, c)
		}
	}
	if len(m.hist) > 1 { // the first poll after start reports no connects
		for k := range m.online {
			if _, still := newOnline[k]; !still {
				prev := m.hist[len(m.hist)-2].clients[k]
				disconnected = append(disconnected, prev)
			}
		}
	} else {
		connected = nil
	}
	m.online = newOnline
	sort.Slice(v.Clients, func(i, j int) bool { return v.Clients[i].User < v.Clients[j].User })
	m.view = v
	onChange, onSeen := m.OnChange, m.OnSeen
	m.mu.Unlock()
	if onChange != nil && (len(connected) > 0 || len(disconnected) > 0) {
		onChange(connected, disconnected)
	}
	if onSeen != nil {
		onSeen(seen)
	}
}

// View returns the latest view.
func (m *Monitor) View() View {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.view
}
