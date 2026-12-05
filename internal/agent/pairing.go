package agent

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

// MakePairBundle creates a single-use pairing token and the `vdsb1.…` string that carries it
// together with the CA certificate. It works on the state directory only, so it can run
// as a separate process next to the running service (which reads the token file on use).
func MakePairBundle(home string, ttl time.Duration, hosts []string) (string, proto.PairBundle, error) {
	var b proto.PairBundle
	cfg, err := LoadConfig(ConfigPath(home))
	if err != nil {
		return "", b, err
	}
	ca, _, _, err := EnsurePKI(home, cfg)
	if err != nil {
		return "", b, err
	}
	if ttl <= 0 {
		ttl = time.Duration(cfg.PairTTLMinutes) * time.Minute
	}
	if len(hosts) == 0 {
		if cfg.PublicHost != "" {
			hosts = append(hosts, cfg.PublicHost)
		}
		hosts = append(hosts, LocalIPs()...)
	}
	port := proto.DefaultPort
	if _, p, err := net.SplitHostPort(cfg.Listen); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			port = n
		}
	}
	tok, err := pki.OpenTokenStore(TokensPath(home)).New(ttl)
	if err != nil {
		return "", b, fmt.Errorf("jeton üretilemedi: %w", err)
	}
	host, _ := os.Hostname()
	fp, _ := pki.FingerprintPEM(ca.PEM)
	b = proto.PairBundle{V: 1, Name: host, Hosts: hosts, Port: port, CA: string(ca.PEM), Token: tok, FP: fp}
	s, err := proto.EncodePair(b)
	return s, b, err
}
