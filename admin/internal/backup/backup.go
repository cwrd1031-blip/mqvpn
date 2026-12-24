// Package backup copies the files mqvpn-admin changes into timestamped
// folders before each change, keeps the newest N, and restores them.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Store manages dir/<YYYYMMDD-HHMMSS[-n]>/ folders.
type Store struct {
	Dir   string
	Keep  int
	Files map[string]string // file name in the backup -> live path
}

// Info describes one backup.
type Info struct {
	ID     string
	Time   time.Time
	Reason string
	Files  []string
}

var idRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}(-[0-9]+)?$`)

// ValidID reports whether id names a backup folder.
func ValidID(id string) bool { return idRe.MatchString(id) }

// Create copies every live file that exists into a new folder.
func (s *Store) Create(reason string) (string, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return "", err
	}
	base := time.Now().UTC().Format("20060102-150405")
	id := base
	for n := 1; ; n++ {
		if _, err := os.Stat(filepath.Join(s.Dir, id)); errors.Is(err, os.ErrNotExist) {
			break
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
	dir := filepath.Join(s.Dir, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	// A backup that could not be written whole (disk full) is not kept: a
	// half one would later be offered for a restore.
	for name, live := range s.Files {
		if err := copyFile(live, filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			os.RemoveAll(dir)
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "REASON"), []byte(reason+"\n"), 0o600); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	s.prune()
	return id, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (s *Store) prune() {
	list, _ := s.List()
	for i := s.Keep; i < len(list); i++ {
		os.RemoveAll(filepath.Join(s.Dir, list[i].ID))
	}
}

// List returns the backups, newest first.
func (s *Store) List() ([]Info, error) {
	ents, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Info
	for _, e := range ents {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		t, _ := time.Parse("20060102-150405", e.Name()[:15])
		in := Info{ID: e.Name(), Time: t}
		if b, err := os.ReadFile(filepath.Join(s.Dir, e.Name(), "REASON")); err == nil {
			// may be empty (written while the disk was full)
			in.Reason = strings.TrimRight(string(b), "\r\n")
		}
		files, _ := os.ReadDir(filepath.Join(s.Dir, e.Name()))
		for _, f := range files {
			if f.Name() != "REASON" {
				in.Files = append(in.Files, f.Name())
			}
		}
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// Restore copies the files of backup id back to their live paths
// (atomically, file by file). It makes a new backup of the current state first.
func (s *Store) Restore(id string) error {
	if !ValidID(id) {
		return errors.New("bad backup id")
	}
	dir := filepath.Join(s.Dir, id)
	if _, err := os.Stat(dir); err != nil {
		return err
	}
	if _, err := s.Create("before restore of " + id); err != nil {
		return err
	}
	for name, live := range s.Files {
		src := filepath.Join(dir, name)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		tmp := live + ".restore.tmp"
		if err := copyFile(src, tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, live); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return nil
}

// WriteTarGz writes backup id as a .tar.gz stream.
func (s *Store) WriteTarGz(id string, w io.Writer) error {
	if !ValidID(id) {
		return errors.New("bad backup id")
	}
	dir := filepath.Join(s.Dir, id)
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: id + "/" + f.Name(), Mode: 0o600, Size: int64(len(data)), ModTime: time.Now()}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
