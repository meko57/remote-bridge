package pki

import (
	"crypto/tls"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestPairingAndMutualTLS(t *testing.T) {
	dir := t.TempDir()
	ca, created, err := LoadOrCreateCA(dir, "test-ca")
	if err != nil || !created {
		t.Fatalf("ca: %v created=%v", err, created)
	}
	ca2, created2, err := LoadOrCreateCA(dir, "test-ca")
	if err != nil || created2 || Fingerprint(ca2.Cert) != Fingerprint(ca.Cert) {
		t.Fatalf("ca reload mismatch: %v", err)
	}
	srv, err := LoadOrCreateServerCert(dir, ca, []string{"vds"}, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}

	key, _, _ := NewClientKey()
	csr, _ := NewCSR(key, "laptop")
	certPEM, cert, err := ca.SignClientCSR(csr, "laptop", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, _ := encodeKey(key)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(srv, ca))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				tc := c.(*tls.Conn)
				if err := tc.Handshake(); err != nil {
					seen <- "handshake-fail"
					return
				}
				pc := tc.ConnectionState().PeerCertificates
				if len(pc) == 0 {
					seen <- "anon"
				} else {
					seen <- Fingerprint(pc[0])
				}
			}(c)
		}
	}()

	dial := func(cfg *tls.Config) error {
		c, err := tls.Dial("tcp", ln.Addr().String(), cfg)
		if err != nil {
			return err
		}
		defer c.Close()
		// TLS 1.3 reports client-cert rejection on first read
		c.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 1)
		_, err = c.Read(buf)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return nil
		}
		return nil
	}

	// authorized client
	cfg, err := ClientTLS(ca.PEM, certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	if err := dial(cfg); err != nil {
		t.Fatalf("authorized dial: %v", err)
	}
	if got := <-seen; got != Fingerprint(cert) {
		t.Fatalf("server saw %q, want client fp", got)
	}

	// anonymous client (pairing)
	anon, _ := ClientTLS(ca.PEM, nil, nil)
	if err := dial(anon); err != nil {
		t.Fatalf("anon dial: %v", err)
	}
	if got := <-seen; got != "anon" {
		t.Fatalf("expected anon, got %q", got)
	}

	// client talking to a server with a different CA must refuse
	otherDir := t.TempDir()
	otherCA, _, _ := LoadOrCreateCA(otherDir, "evil")
	otherSrv, _ := LoadOrCreateServerCert(otherDir, otherCA, []string{"evil"}, []net.IP{net.ParseIP("127.0.0.1")})
	ln2, _ := tls.Listen("tcp", "127.0.0.1:0", ServerTLS(otherSrv, otherCA))
	defer ln2.Close()
	go func() {
		c, err := ln2.Accept()
		if err == nil {
			c.(*tls.Conn).Handshake()
			c.Close()
		}
	}()
	if _, err := tls.Dial("tcp", ln2.Addr().String(), cfg); err == nil {
		t.Fatal("client accepted a server signed by a foreign CA")
	}

	// client cert from a foreign CA must be rejected by our server
	fkey, fkeyPEM, _ := NewClientKey()
	fcsr, _ := NewCSR(fkey, "intruder")
	fcert, _, _ := otherCA.SignClientCSR(fcsr, "intruder", time.Hour)
	fcfg, _ := ClientTLS(ca.PEM, fcert, fkeyPEM)
	if c, err := tls.Dial("tcp", ln.Addr().String(), fcfg); err == nil {
		c.SetReadDeadline(time.Now().Add(time.Second))
		_, rerr := c.Read(make([]byte, 1))
		c.Close()
		if rerr == nil {
			t.Fatal("foreign client cert was accepted")
		}
	}
}

func TestTokensAreSingleUseAndExpire(t *testing.T) {
	ts := OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	tok, err := ts.New(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if ok, win := ts.Consume("wrong"); ok || !win {
		t.Fatalf("wrong token: ok=%v window=%v", ok, win)
	}
	if ok, _ := ts.Consume(tok); !ok {
		t.Fatal("valid token rejected")
	}
	if ok, win := ts.Consume(tok); ok || win {
		t.Fatalf("token reuse: ok=%v window=%v", ok, win)
	}
	short, _ := ts.New(50 * time.Millisecond)
	time.Sleep(120 * time.Millisecond)
	if ok, _ := ts.Consume(short); ok {
		t.Fatal("expired token accepted")
	}
}

func TestRegistryRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authorized.json")
	r, _ := OpenRegistry(path)
	a, _ := r.Add("pc", "aaaaaaaaaaaaaaaa")
	b, _ := r.Add("pc", "bbbbbbbbbbbbbbbb")
	if a.Name == b.Name {
		t.Fatal("duplicate names not disambiguated")
	}
	if _, ok := r.Lookup("aaaaaaaaaaaaaaaa"); !ok {
		t.Fatal("lookup failed")
	}
	// a second handle (as the CLI would be) revokes; the first must notice
	r2, _ := OpenRegistry(path)
	if r2.Remove(a.Name) != 1 {
		t.Fatal("remove failed")
	}
	if _, ok := r.Lookup("aaaaaaaaaaaaaaaa"); ok {
		t.Fatal("revoked client still authorized in running process")
	}
	if _, ok := r.Lookup("bbbbbbbbbbbbbbbb"); !ok {
		t.Fatal("unrelated client lost")
	}
}
