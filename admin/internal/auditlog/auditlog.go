// Package auditlog keeps the admin event log as JSON lines, one file per day,
// deleted after the retention period.
package auditlog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Event is one log line.
type Event struct {
	Time   time.Time `json:"time"`
	Actor  string    `json:"actor"`  // admin, enroll, system
	IP     string    `json:"ip,omitempty"`
	Action string    `json:"action"` // login, login_failed, add, remove, disable, enable, new_key, enroll, approve, reject, settings, restore, connect, disconnect
	Target string    `json:"target,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// Log writes events to dir/log-YYYY-MM-DD.jsonl.
type Log struct {
	dir       string
	retention time.Duration
	mu        sync.Mutex
	echo      func(Event)
}

// Open creates the log directory.
func Open(dir string, retentionDays int, echo func(Event)) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := &Log{dir: dir, retention: time.Duration(retentionDays) * 24 * time.Hour, echo: echo}
	l.Prune()
	return l, nil
}

func (l *Log) file(t time.Time) string {
	return filepath.Join(l.dir, "log-"+t.UTC().Format("2006-01-02")+".jsonl")
}

// Add appends an event. Errors are ignored: the log must never stop an action.
func (l *Log) Add(e Event) {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.file(e.Time), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		f.Write(append(b, '\n'))
		f.Close()
	}
	if l.echo != nil {
		l.echo(e)
	}
}

// Prune deletes files older than the retention.
func (l *Log) Prune() {
	ents, _ := os.ReadDir(l.dir)
	cut := time.Now().UTC().Add(-l.retention).Format("2006-01-02")
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, "log-") && strings.HasSuffix(n, ".jsonl") {
			if d := strings.TrimSuffix(strings.TrimPrefix(n, "log-"), ".jsonl"); d < cut {
				os.Remove(filepath.Join(l.dir, n))
			}
		}
	}
}

// Query returns the newest events first, at most limit, whose target
// contains filter (case-insensitive) when filter is set.
func (l *Log) Query(filter string, limit int) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	ents, _ := os.ReadDir(l.dir)
	var files []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "log-") {
			files = append(files, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	filter = strings.ToLower(filter)
	var out []Event
	for _, name := range files {
		f, err := os.Open(filepath.Join(l.dir, name))
		if err != nil {
			continue
		}
		var day []Event
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue
			}
			if filter != "" && !strings.Contains(strings.ToLower(e.Target), filter) &&
				!strings.Contains(strings.ToLower(e.Action), filter) {
				continue
			}
			day = append(day, e)
		}
		f.Close()
		for i := len(day) - 1; i >= 0; i-- {
			out = append(out, day[i])
			if len(out) >= limit {
				return out
			}
		}
	}
	return out
}
