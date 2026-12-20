// Package fakectl is an in-memory mqvpn control API for tests.
package fakectl

import (
	"bufio"
	"encoding/json"
	"net"
	"sort"
	"sync"
)

// Server answers add_user, remove_user, list_users, get_status, get_stats
// and get_build_info like mqvpn-server does.
type Server struct {
	Addr string

	mu    sync.Mutex
	users map[string][2]string // name -> key, ip
	ln    net.Listener
	// Down makes every request fail (the server is not running).
	Down bool
}

// Start listens on 127.0.0.1 with a free port.
func Start() (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{Addr: ln.Addr().String(), users: map[string][2]string{}, ln: ln}
	go s.serve()
	return s, nil
}

// Close stops the listener.
func (s *Server) Close() { s.ln.Close() }

// Users returns the live users: name -> key.
func (s *Server) Users() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for n, v := range s.users {
		out[n] = v[0]
	}
	return out
}

func (s *Server) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	var req map[string]string
	if json.Unmarshal(line, &req) != nil {
		return
	}
	s.mu.Lock()
	down := s.Down
	var out any
	switch {
	case down:
		out = map[string]any{"ok": false, "error": "unavailable"}
	case req["cmd"] == "add_user":
		s.users[req["name"]] = [2]string{req["key"], req["ip"]}
		out = map[string]any{"ok": true}
	case req["cmd"] == "remove_user":
		if _, ok := s.users[req["name"]]; !ok {
			out = map[string]any{"ok": false, "error": "user not found"}
		} else {
			delete(s.users, req["name"])
			out = map[string]any{"ok": true}
		}
	case req["cmd"] == "list_users":
		names := []string{}
		for n := range s.users {
			names = append(names, n)
		}
		sort.Strings(names)
		out = map[string]any{"ok": true, "users": names}
	case req["cmd"] == "get_status":
		out = map[string]any{"ok": true, "n_clients": 0, "clients": []any{}}
	case req["cmd"] == "get_stats":
		out = map[string]any{"ok": true, "n_clients": 0, "uptime_sec": 1}
	case req["cmd"] == "get_build_info":
		out = map[string]any{"ok": true, "version": "0.24.0"}
	default:
		out = map[string]any{"ok": false, "error": "unknown command"}
	}
	s.mu.Unlock()
	b, _ := json.Marshal(out)
	c.Write(append(b, '\n'))
}
