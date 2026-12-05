// Package pki implements the tiny private PKI behind VdsBridge:
// a per-VDS CA, a server certificate, and client certificates signed from
// client-generated CSRs (private keys never leave the client).
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type CA struct {
	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
	PEM  []byte
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n.Add(n, big.NewInt(1))
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func encodeKey(k *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func decodeKey(p []byte) (*ecdsa.PrivateKey, error) {
	b, _ := pem.Decode(p)
	if b == nil {
		return nil, errors.New("anahtar PEM okunamadı")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("beklenen ECDSA anahtarı değil")
	}
	return ek, nil
}

func decodeCert(p []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(p)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("sertifika PEM okunamadı")
	}
	return x509.ParseCertificate(b.Bytes)
}

func certPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// LoadOrCreateCA loads ca.crt/ca.key from dir or creates a fresh 10-year CA.
func LoadOrCreateCA(dir, commonName string) (*CA, bool, error) {
	crtPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	if cp, err := os.ReadFile(crtPath); err == nil {
		kp, err := os.ReadFile(keyPath)
		if err != nil {
			return nil, false, fmt.Errorf("ca.key okunamadı: %w", err)
		}
		cert, err := decodeCert(cp)
		if err != nil {
			return nil, false, err
		}
		key, err := decodeKey(kp)
		if err != nil {
			return nil, false, err
		}
		return &CA{Cert: cert, Key: key, PEM: cp}, false, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"VdsBridge"}},
		NotBefore:             now.Add(-24 * time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, false, err
	}
	cert, _ := x509.ParseCertificate(der)
	kp, err := encodeKey(key)
	if err != nil {
		return nil, false, err
	}
	cp := certPEM(der)
	if err := writeFile(keyPath, kp, 0o600); err != nil {
		return nil, false, err
	}
	if err := writeFile(crtPath, cp, 0o644); err != nil {
		return nil, false, err
	}
	return &CA{Cert: cert, Key: key, PEM: cp}, true, nil
}

// LoadOrCreateServerCert returns a valid server certificate for the requested names,
// reissuing it when it is missing, expiring, or does not cover the requested SANs.
func LoadOrCreateServerCert(dir string, ca *CA, dnsNames []string, ips []net.IP) (tls.Certificate, error) {
	crtPath, keyPath := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	if cp, err := os.ReadFile(crtPath); err == nil {
		if kp, err := os.ReadFile(keyPath); err == nil {
			if cert, err := decodeCert(cp); err == nil && coversSANs(cert, ca, dnsNames, ips) {
				if pair, err := tls.X509KeyPair(cp, kp); err == nil {
					return pair, nil
				}
			}
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	cn := "vdsbridge"
	if len(dnsNames) > 0 {
		cn = dnsNames[0]
	}
	tpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"VdsBridge"}},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.AddDate(3, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kp, err := encodeKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	cp := certPEM(der)
	if err := writeFile(keyPath, kp, 0o600); err != nil {
		return tls.Certificate{}, err
	}
	if err := writeFile(crtPath, cp, 0o644); err != nil {
		return tls.Certificate{}, err
	}
	return tls.X509KeyPair(cp, kp)
}

func coversSANs(cert *x509.Certificate, ca *CA, dns []string, ips []net.IP) bool {
	if time.Until(cert.NotAfter) < 30*24*time.Hour {
		return false
	}
	if cert.CheckSignatureFrom(ca.Cert) != nil {
		return false
	}
	have := map[string]bool{}
	for _, d := range cert.DNSNames {
		have["d:"+strings.ToLower(d)] = true
	}
	for _, ip := range cert.IPAddresses {
		have["i:"+ip.String()] = true
	}
	for _, d := range dns {
		if !have["d:"+strings.ToLower(d)] {
			return false
		}
	}
	for _, ip := range ips {
		if !have["i:"+ip.String()] {
			return false
		}
	}
	return true
}

// NewClientKey generates a P-256 key and returns it with its PKCS#8 PEM.
func NewClientKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	kp, err := encodeKey(key)
	return key, kp, err
}

func NewCSR(key *ecdsa.PrivateKey, name string) ([]byte, error) {
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: name},
	}, key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

var nameRe = regexp.MustCompile(`[^A-Za-z0-9._ -]+`)

func SanitizeName(s string) string {
	s = strings.TrimSpace(nameRe.ReplaceAllString(s, ""))
	if len(s) > 48 {
		s = s[:48]
	}
	if s == "" {
		s = "client"
	}
	return s
}

// SignClientCSR validates the CSR and issues a client-auth certificate. Only the
// public key is taken from the CSR; the subject name is set by the CA.
func (ca *CA) SignClientCSR(csrPEM []byte, name string, validity time.Duration) ([]byte, *x509.Certificate, error) {
	b, _ := pem.Decode(csrPEM)
	if b == nil || b.Type != "CERTIFICATE REQUEST" {
		return nil, nil, errors.New("CSR PEM okunamadı")
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		return nil, nil, err
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, nil, errors.New("CSR imzası geçersiz")
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, nil, errors.New("yalnızca ECDSA P-256 anahtarları kabul edilir")
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: SanitizeName(name), Organization: []string{"VdsBridge client"}},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.Add(validity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.Cert, pub, ca.Key)
	if err != nil {
		return nil, nil, err
	}
	cert, _ := x509.ParseCertificate(der)
	return certPEM(der), cert, nil
}

func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func FingerprintPEM(p []byte) (string, error) {
	c, err := decodeCert(p)
	if err != nil {
		return "", err
	}
	return Fingerprint(c), nil
}

// FormatFP renders a hex fingerprint as AB:CD:EF... for humans.
func FormatFP(fp string) string {
	fp = strings.ToUpper(fp)
	var parts []string
	for i := 0; i+2 <= len(fp); i += 2 {
		parts = append(parts, fp[i:i+2])
	}
	return strings.Join(parts, ":")
}

// ServerTLS: TLS 1.3 only; a client certificate is optional at the TLS layer
// (so unpaired clients can reach /v1/pair) but must chain to our CA when given.
func ServerTLS(server tls.Certificate, ca *CA) *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{server},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    pool,
	}
}

// ClientTLS pins the connection to the VDS CA. Hostname is deliberately not
// checked (VDS are often reached by IP behind NAT); trust comes from the CA only.
// certPEM/keyPEM may be nil while pairing.
func ClientTLS(caPEM, certPEMData, keyPEM []byte) (*tls.Config, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("CA sertifikası okunamadı")
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("sunucu sertifika göndermedi")
			}
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{
				Roots:         pool,
				Intermediates: inter,
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			if err != nil {
				return fmt.Errorf("sunucu sertifikası güvenilir CA ile doğrulanamadı: %w", err)
			}
			return nil
		},
	}
	if len(certPEMData) > 0 {
		pair, err := tls.X509KeyPair(certPEMData, keyPEM)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}
