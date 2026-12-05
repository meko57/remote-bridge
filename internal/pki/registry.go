package pki

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// ---- authorized clients ----

type Client struct {
	Name     string    `json:"name"`
	FP       string    `json:"fp"`
	Issued   time.Time `json:"issued"`
	LastSeen time.Time `json:"last_seen,omitempty"`
	LastIP   string    `json:"last_ip,omitempty"`
}

// Registry is the on-disk list of authorized client certificate fingerprints.
// It is re-read when the file changes so `vdsagent revoke` takes effect immediately
// in the running service.
type Registry struct {
	path    string
	mu      sync.Mutex
	clients []Client
	mtime   time.Time
	size    int64
	lastW   time.Time
}

func OpenRegistry(path string) (*Registry, error) {
	r := &Registry{path: path}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r, r.reload(true)
}

func (r *Registry) reload(force bool) error {
	st, err := os.Stat(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			r.clients = nil
			return nil
		}
		return err
	}
	if !force && st.ModTime().Equal(r.mtime) && st.Size() == r.size {
		return nil
	}
	b, err := os.ReadFile(r.path)
	if err != nil {
		return err
	}
	var cs []Client
	if len(strings.TrimSpace(string(b))) > 0 {
		if err := json.Unmarshal(b, &cs); err != nil {
			return fmt.Errorf("%s bozuk: %w", r.path, err)
		}
	}
	r.clients, r.mtime, r.size = cs, st.ModTime(), st.Size()
	return nil
}

func (r *Registry) save() error {
	b, _ := json.MarshalIndent(r.clients, "", "  ")
	if err := writeFile(r.path, b, 0o600); err != nil {
		return err
	}
	if st, err := os.Stat(r.path); err == nil {
		r.mtime, r.size = st.ModTime(), st.Size()
	}
	return nil
}

func (r *Registry) Add(name, fp string) (Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reload(false); err != nil {
		return Client{}, err
	}
	base, n := SanitizeName(name), 1
	final := base
	for {
		clash := false
		for _, c := range r.clients {
			if strings.EqualFold(c.Name, final) {
				clash = true
			}
		}
		if !clash {
			break
		}
		n++
		final = fmt.Sprintf("%s-%d", base, n)
	}
	c := Client{Name: final, FP: fp, Issued: time.Now().UTC()}
	r.clients = append(r.clients, c)
	return c, r.save()
}

func (r *Registry) Lookup(fp string) (Client, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.reload(false)
	for _, c := range r.clients {
		if subtle.ConstantTimeCompare([]byte(c.FP), []byte(fp)) == 1 {
			return c, true
		}
	}
	return Client{}, false
}

// Touch records last-seen metadata, writing at most once a minute.
func (r *Registry) Touch(fp, ip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.reload(false)
	for i := range r.clients {
		if r.clients[i].FP == fp {
			r.clients[i].LastSeen, r.clients[i].LastIP = time.Now().UTC(), ip
			if time.Since(r.lastW) > time.Minute {
				r.lastW = time.Now()
				_ = r.save()
			}
			return
		}
	}
}

func (r *Registry) Remove(nameOrFP string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.reload(false)
	var keep []Client
	removed := 0
	q := strings.ToLower(strings.ReplaceAll(nameOrFP, ":", ""))
	for _, c := range r.clients {
		if strings.EqualFold(c.Name, nameOrFP) || (len(q) >= 8 && strings.HasPrefix(c.FP, q)) {
			removed++
			continue
		}
		keep = append(keep, c)
	}
	if removed > 0 {
		r.clients = keep
		_ = r.save()
	}
	return removed
}

func (r *Registry) List() []Client {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.reload(false)
	return append([]Client(nil), r.clients...)
}

// ---- single-use pairing tokens ----

type tokenEntry struct {
	Hash    string    `json:"hash"`
	Expires time.Time `json:"expires"`
}

type TokenStore struct {
	path string
	mu   sync.Mutex
}

func OpenTokenStore(path string) *TokenStore { return &TokenStore{path: path} }

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func (s *TokenStore) load() []tokenEntry {
	b, err := os.ReadFile(s.path)
	if err != nil {
		return nil
	}
	var es []tokenEntry
	_ = json.Unmarshal(b, &es)
	now := time.Now()
	out := es[:0]
	for _, e := range es {
		if e.Expires.After(now) {
			out = append(out, e)
		}
	}
	return out
}

func (s *TokenStore) save(es []tokenEntry) error {
	b, _ := json.Marshal(es)
	return writeFile(s.path, b, 0o600)
}

// New creates a token valid for ttl and returns the plaintext (never stored).
func (s *TokenStore) New(ttl time.Duration) (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	es := append(s.load(), tokenEntry{Hash: hashToken(tok), Expires: time.Now().Add(ttl)})
	return tok, s.save(es)
}

// Consume validates and burns a token. It reports whether any pairing window is open.
func (s *TokenStore) Consume(tok string) (ok bool, windowOpen bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	es := s.load()
	windowOpen = len(es) > 0
	want := []byte(hashToken(tok))
	idx := -1
	for i, e := range es {
		if subtle.ConstantTimeCompare([]byte(e.Hash), want) == 1 {
			idx = i
		}
	}
	if idx < 0 {
		_ = s.save(es)
		return false, windowOpen
	}
	es = append(es[:idx], es[idx+1:]...)
	if err := s.save(es); err != nil {
		return false, windowOpen
	}
	return true, windowOpen
}

func (s *TokenStore) Revoke() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.save(nil)
}

var ErrNoWindow = errors.New("eşleştirme penceresi kapalı: VDS'te 'vdsagent pair' çalıştırın")
