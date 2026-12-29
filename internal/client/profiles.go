// Package client is the PC side of VdsBridge: profile storage, the API client,
// resumable transfers and the session wake-up.
package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"vdsbridge/internal/pki"
)

// Profile is one paired VDS. The private key is not part of it: it lives
// DPAPI-encrypted in its own file and never leaves this PC.
type Profile struct {
	Name       string   `json:"name"`
	Hosts      []string `json:"hosts"`
	Port       int      `json:"port"`
	ServerName string   `json:"server_name,omitempty"`
	CA         string   `json:"ca"`
	CAFP       string   `json:"ca_fp"`
	Cert       string   `json:"cert"`
	ClientName string   `json:"client_name"`
	RDPHost    string   `json:"rdp_host,omitempty"`
	RDPPort    int      `json:"rdp_port,omitempty"`
	AddedAt    string   `json:"added_at"`
}

type storeFile struct {
	Default  string    `json:"default,omitempty"`
	Profiles []Profile `json:"profiles"`
}

// Store keeps profiles under %APPDATA%\VdsBridge (or VDSBRIDGE_CLIENT_HOME).
type Store struct {
	Dir string
	// Gate, when set, is consulted before every call of the clients this store opens (see AppGate).
	Gate func(source string) error
	mu   sync.Mutex
}

func ClientHome() string {
	if h := os.Getenv("VDSBRIDGE_CLIENT_HOME"); h != "" {
		return h
	}
	if ad := os.Getenv("APPDATA"); ad != "" {
		return filepath.Join(ad, "VdsBridge")
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".vdsbridge")
	}
	return ".vdsbridge"
}

func OpenStore(dir string) *Store {
	if dir == "" {
		dir = ClientHome()
	}
	return &Store{Dir: dir}
}

func (s *Store) path() string { return filepath.Join(s.Dir, "profiles.json") }

func (s *Store) keyPath(name string) string {
	return filepath.Join(s.Dir, "keys", pki.SanitizeName(name)+".key")
}

func (s *Store) load() (storeFile, error) {
	var f storeFile
	b, err := os.ReadFile(s.path())
	if err != nil {
		if os.IsNotExist(err) {
			return f, nil
		}
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("%s okunamadı: %w", s.path(), err)
	}
	return f, nil
}

func (s *Store) save(f storeFile) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(f, "", "  ")
	tmp := s.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path())
}

// List returns all profiles, sorted by name, and the default profile's name.
func (s *Store) List() ([]Profile, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return nil, "", err
	}
	sort.Slice(f.Profiles, func(i, j int) bool { return strings.ToLower(f.Profiles[i].Name) < strings.ToLower(f.Profiles[j].Name) })
	def := f.Default
	if def == "" && len(f.Profiles) == 1 {
		def = f.Profiles[0].Name
	}
	return f.Profiles, def, nil
}

// Get finds a profile by name (case-insensitive). An empty name selects $VDS_SERVER,
// then the default profile, then the only profile.
func (s *Store) Get(name string) (Profile, error) {
	if name == "" {
		name = os.Getenv("VDS_SERVER")
	}
	list, def, err := s.List()
	if err != nil {
		return Profile{}, err
	}
	if len(list) == 0 {
		return Profile{}, errors.New("kayıtlı VDS yok; VDS'te 'vdsagent pair' çalıştırıp çıkan dizeyi VdsBridge uygulamasına yapıştırın")
	}
	if name == "" {
		name = def
	}
	if name == "" {
		var names []string
		for _, p := range list {
			names = append(names, p.Name)
		}
		return Profile{}, fmt.Errorf("birden çok VDS var (%s); 'server' belirtin veya VdsBridge uygulamasında birini varsayılan yapın", strings.Join(names, ", "))
	}
	for _, p := range list {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return Profile{}, fmt.Errorf("'%s' adlı VDS profili yok", name)
}

// Save stores (or replaces) a profile and its DPAPI-protected private key.
func (s *Store) Save(p Profile, keyPEM []byte, makeDefault bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return err
	}
	if p.AddedAt == "" {
		p.AddedAt = time.Now().Format(time.RFC3339)
	}
	enc, err := Protect(keyPEM)
	if err != nil {
		return fmt.Errorf("özel anahtar korunamadı (DPAPI): %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.keyPath(p.Name)), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(s.keyPath(p.Name), enc, 0o600); err != nil {
		return err
	}
	replaced := false
	for i := range f.Profiles {
		if strings.EqualFold(f.Profiles[i].Name, p.Name) {
			f.Profiles[i] = p
			replaced = true
		}
	}
	if !replaced {
		f.Profiles = append(f.Profiles, p)
	}
	if makeDefault || f.Default == "" {
		f.Default = p.Name
	}
	return s.save(f)
}

// Update changes non-secret fields of an existing profile.
func (s *Store) Update(name string, mutate func(*Profile)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return err
	}
	for i := range f.Profiles {
		if strings.EqualFold(f.Profiles[i].Name, name) {
			mutate(&f.Profiles[i])
			return s.save(f)
		}
	}
	return fmt.Errorf("'%s' adlı VDS profili yok", name)
}

func (s *Store) SetDefault(name string) error {
	p, err := s.Get(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return err
	}
	f.Default = p.Name
	return s.save(f)
}

// Remove deletes a profile and its key. The VDS still lists the client until
// `vdsagent revoke` is run there.
func (s *Store) Remove(name string) error {
	p, err := s.Get(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return err
	}
	var keep []Profile
	for _, q := range f.Profiles {
		if !strings.EqualFold(q.Name, p.Name) {
			keep = append(keep, q)
		}
	}
	f.Profiles = keep
	if strings.EqualFold(f.Default, p.Name) {
		f.Default = ""
	}
	_ = os.Remove(s.keyPath(p.Name))
	return s.save(f)
}

// LoadKey decrypts the private key of a profile.
func (s *Store) LoadKey(name string) ([]byte, error) {
	enc, err := os.ReadFile(s.keyPath(name))
	if err != nil {
		return nil, fmt.Errorf("özel anahtar okunamadı (%s): %w", name, err)
	}
	key, err := Unprotect(enc)
	if err != nil {
		return nil, fmt.Errorf("özel anahtar çözülemedi; bu profil başka bir Windows kullanıcısı/bilgisayarında oluşturulmuş olabilir, yeniden eşleştirin: %w", err)
	}
	return key, nil
}
