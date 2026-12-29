package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"vdsbridge/internal/pki"
	"vdsbridge/internal/proto"
)

// APIError is an error answered by the agent (or a transport failure with Status 0).
type APIError struct {
	Status int
	Code   string
	Msg    string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s [%s]", e.Msg, e.Code)
	}
	return e.Msg
}

// IsCode reports whether err is an APIError with the given code.
func IsCode(err error, code string) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == code
}

type Client struct {
	P Profile
	// Source names the front-end for the agent's audit log and the live view
	// (X-Vds-Source): "cli" by default, "mcp" for the MCP server, "viewer" for the live view.
	Source string

	gate func(source string) error // refuses calls while the live-view app is closed (see gate.go)
	hc   *http.Client
	mu   sync.Mutex
	last string
}

// Open builds a client for a stored profile (decrypting its key with DPAPI).
func (s *Store) Open(name string) (*Client, error) {
	p, err := s.Get(name)
	if err != nil {
		return nil, err
	}
	key, err := s.LoadKey(p.Name)
	if err != nil {
		return nil, err
	}
	c, err := New(p, key)
	if err != nil {
		return nil, err
	}
	c.gate = s.Gate
	return c, nil
}

func New(p Profile, keyPEM []byte) (*Client, error) {
	tc, err := pki.ClientTLS([]byte(p.CA), []byte(p.Cert), keyPEM)
	if err != nil {
		return nil, err
	}
	if len(p.Hosts) == 0 {
		return nil, errors.New("profilde VDS adresi yok")
	}
	if p.Port == 0 {
		p.Port = proto.DefaultPort
	}
	c := &Client{P: p, Source: "cli"}
	c.hc = &http.Client{Transport: &http.Transport{
		TLSClientConfig:     tc,
		DialContext:         c.dial,
		TLSHandshakeTimeout: 15 * time.Second,
		IdleConnTimeout:     110 * time.Second, // just under the agent's 2 minutes: fewer new handshakes
		MaxIdleConnsPerHost: 4,
	}}
	return c, nil
}

func (c *Client) Close() { c.hc.CloseIdleConnections() }

// Host returns the address that last worked (or the first configured one).
func (c *Client) Host() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last != "" {
		return c.last
	}
	return c.P.Hosts[0]
}

func (c *Client) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	hosts := append([]string(nil), c.P.Hosts...)
	c.mu.Lock()
	if c.last != "" {
		for i, h := range hosts {
			if h == c.last {
				hosts[0], hosts[i] = hosts[i], hosts[0]
			}
		}
	}
	c.mu.Unlock()
	var errs []string
	for _, h := range hosts {
		d := net.Dialer{Timeout: 6 * time.Second, KeepAlive: 30 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(h, strconv.Itoa(c.P.Port)))
		if err == nil {
			c.mu.Lock()
			c.last = h
			c.mu.Unlock()
			return conn, nil
		}
		errs = append(errs, err.Error())
		if ctx.Err() != nil {
			break
		}
	}
	return nil, &APIError{Code: "unreachable", Msg: fmt.Sprintf("VDS'e bağlanılamadı (%s:%d): %s — ajan çalışıyor mu, güvenlik duvarı/sağlayıcı paneli bağlantı noktasını açıyor mu?", strings.Join(c.P.Hosts, ","), c.P.Port, strings.Join(errs, "; "))}
}

func (c *Client) req(ctx context.Context, method, path string, body io.Reader, hdr map[string]string) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, "https://vds"+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return c.send(r)
}

// send is the only way out to the VDS: every call, uploads included, passes the app gate here and
// names its front-end for the agent's audit log.
func (c *Client) send(r *http.Request) (*http.Response, error) {
	if c.gate != nil {
		if err := c.gate(c.Source); err != nil {
			return nil, err
		}
	}
	if c.Source != "" {
		r.Header.Set(proto.HeaderSource, c.Source)
	}
	resp, err := c.hc.Do(r)
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) {
			return nil, ae
		}
		return nil, &APIError{Code: "transport", Msg: err.Error()}
	}
	return resp, nil
}

func decodeErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var ae proto.APIError
	if json.Unmarshal(b, &ae) == nil && ae.Error != "" {
		return &APIError{Status: resp.StatusCode, Code: ae.Code, Msg: ae.Error}
	}
	msg := strings.TrimSpace(string(b))
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return &APIError{Status: resp.StatusCode, Msg: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg)}
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var rd io.Reader
	hdr := map[string]string{}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
		hdr["Content-Type"] = "application/json"
	}
	resp, err := c.req(ctx, method, path, rd, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return decodeErr(resp)
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return &APIError{Status: resp.StatusCode, Code: "bad_response", Msg: "yanıt çözülemedi: " + err.Error()}
	}
	return nil
}

func query(path string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

// ---- basic ----

type PingResult struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Time    string `json:"time"`
	Client  string `json:"client"`
}

func (c *Client) Ping(ctx context.Context) (PingResult, error) {
	var out PingResult
	err := c.doJSON(ctx, "GET", "/v1/ping", nil, &out)
	return out, err
}

func (c *Client) Info(ctx context.Context) (proto.Info, error) {
	var out proto.Info
	err := c.doJSON(ctx, "GET", "/v1/info", nil, &out)
	return out, err
}

func (c *Client) SessionStatus(ctx context.Context) (proto.SessionStatus, error) {
	var out proto.SessionStatus
	err := c.doJSON(ctx, "GET", "/v1/session/status", nil, &out)
	return out, err
}

// Activity long-polls the agent's activity feed: it returns the entries after `after` (of the
// given epoch; "" on the first call), waiting up to `wait` for news.
func (c *Client) Activity(ctx context.Context, epoch string, after uint64, wait time.Duration) (proto.ActivityBatch, error) {
	var out proto.ActivityBatch
	secs := int(wait / time.Second)
	if secs > 30 {
		secs = 30
	}
	path := query("/v1/activity", "epoch", epoch, "after", strconv.FormatUint(after, 10), "wait", strconv.Itoa(secs))
	ctx, cancel := context.WithTimeout(ctx, wait+20*time.Second)
	defer cancel()
	err := c.doJSON(ctx, "GET", path, nil, &out)
	return out, err
}

// Control reads the pause switch.
func (c *Client) Control(ctx context.Context) (proto.ControlState, error) {
	var out proto.ControlState
	err := c.doJSON(ctx, "GET", "/v1/control", nil, &out)
	return out, err
}

// SetPaused turns the pause switch on or off.
func (c *Client) SetPaused(ctx context.Context, paused bool, reason string) (proto.ControlState, error) {
	var out proto.ControlState
	err := c.doJSON(ctx, "POST", "/v1/control", proto.ControlRequest{Paused: paused, Reason: reason}, &out)
	return out, err
}

func (c *Client) AttachConsole(ctx context.Context) (proto.SessionStatus, error) {
	var out proto.SessionStatus
	err := c.doJSON(ctx, "POST", "/v1/session/attach-console", nil, &out)
	return out, err
}

// ---- exec ----

// Exec runs a command. The call's context deadline is derived from the command timeout.
func (c *Client) Exec(ctx context.Context, req proto.ExecRequest) (proto.ExecResult, error) {
	var out proto.ExecResult
	wait := 60 * time.Second
	if !req.Background {
		t := req.TimeoutSec
		if t <= 0 {
			t = 120
		}
		wait = time.Duration(t)*time.Second + 60*time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	err := c.doJSON(ctx, "POST", "/v1/exec", req, &out)
	return out, err
}

func (c *Client) JobList(ctx context.Context) ([]proto.JobInfo, error) {
	var out []proto.JobInfo
	err := c.doJSON(ctx, "POST", "/v1/jobs", proto.JobRequest{Op: "list"}, &out)
	return out, err
}

func (c *Client) JobStatus(ctx context.Context, id string) (proto.JobInfo, error) {
	var out proto.JobInfo
	err := c.doJSON(ctx, "POST", "/v1/jobs", proto.JobRequest{Op: "status", ID: id}, &out)
	return out, err
}

// JobOutput reads job output from offset (negative = last -offset bytes).
func (c *Client) JobOutput(ctx context.Context, id string, offset int64, maxBytes int) (proto.JobOutput, error) {
	var out proto.JobOutput
	err := c.doJSON(ctx, "POST", "/v1/jobs", proto.JobRequest{Op: "output", ID: id, Offset: offset, MaxBytes: maxBytes}, &out)
	return out, err
}

func (c *Client) JobKill(ctx context.Context, id string) error {
	return c.doJSON(ctx, "POST", "/v1/jobs", proto.JobRequest{Op: "kill", ID: id}, nil)
}

// ---- files ----

func (c *Client) FsList(ctx context.Context, path string) (proto.FileList, error) {
	var out proto.FileList
	err := c.doJSON(ctx, "GET", query("/v1/fs/list", "path", path), nil, &out)
	return out, err
}

func (c *Client) FsStat(ctx context.Context, path string) (proto.FileStat, error) {
	var out proto.FileStat
	err := c.doJSON(ctx, "GET", query("/v1/fs/stat", "path", path), nil, &out)
	return out, err
}

func (c *Client) FsOp(ctx context.Context, req proto.FsOpRequest) (proto.FsOpResult, error) {
	var out proto.FsOpResult
	err := c.doJSON(ctx, "POST", "/v1/fs/ops", req, &out)
	return out, err
}

// ---- desktop ----

// Screenshot returns the encoded image and its metadata. With a.IfHash the image is empty and
// meta.Unchanged is set when the screen still shows the picture with that hash.
func (c *Client) Screenshot(ctx context.Context, a proto.ScreenshotArgs) ([]byte, proto.ScreenMeta, error) {
	var meta proto.ScreenMeta
	var reg []string
	for _, n := range a.Region {
		reg = append(reg, strconv.Itoa(n))
	}
	cur := "1"
	if !a.Cursor {
		cur = "0"
	}
	path := query("/v1/desktop/screenshot",
		"monitor", strconv.Itoa(a.Monitor), "max_edge", strconv.Itoa(a.MaxEdge), "format", a.Format,
		"quality", strconv.Itoa(a.Quality), "cursor", cur, "region", strings.Join(reg, ","), "if_hash", a.IfHash)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	resp, err := c.req(ctx, "GET", path, nil, nil)
	if err != nil {
		return nil, meta, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, meta, decodeErr(resp)
	}
	var img []byte
	if n := resp.ContentLength; n >= 0 && n <= 64<<20 { // the size is known: read into one buffer
		img = make([]byte, n)
		_, err = io.ReadFull(resp.Body, img)
	} else {
		img, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	}
	if err != nil {
		return nil, meta, &APIError{Code: "transport", Msg: err.Error()}
	}
	if raw, err := base64.StdEncoding.DecodeString(resp.Header.Get("X-Vds-Meta")); err == nil {
		_ = json.Unmarshal(raw, &meta)
	}
	if meta.Mime == "" {
		meta.Mime = resp.Header.Get("Content-Type")
	}
	return img, meta, nil
}

// Input sends mouse/keyboard actions; the raw JSON answer of the helper is returned.
func (c *Client) Input(ctx context.Context, actions []proto.InputAction) (json.RawMessage, error) {
	var out json.RawMessage
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err := c.doJSON(ctx, "POST", "/v1/desktop/input", proto.InputRequest{Actions: actions}, &out)
	return out, err
}

func (c *Client) Display(ctx context.Context) (proto.DisplayInfo, error) {
	var out proto.DisplayInfo
	err := c.doJSON(ctx, "GET", "/v1/desktop/display", nil, &out)
	return out, err
}

func (c *Client) Windows(ctx context.Context) ([]proto.WindowInfo, error) {
	var out []proto.WindowInfo
	err := c.doJSON(ctx, "GET", "/v1/desktop/windows", nil, &out)
	return out, err
}

func (c *Client) WindowAction(ctx context.Context, hwnd uint64, action string) error {
	return c.doJSON(ctx, "POST", "/v1/desktop/windows", proto.WindowActionRequest{HWND: hwnd, Action: action}, nil)
}

func (c *Client) ClipboardGet(ctx context.Context) (string, error) {
	var out proto.ClipboardRequest
	err := c.doJSON(ctx, "GET", "/v1/desktop/clipboard", nil, &out)
	return out.Text, err
}

func (c *Client) ClipboardSet(ctx context.Context, text string) error {
	return c.doJSON(ctx, "PUT", "/v1/desktop/clipboard", proto.ClipboardRequest{Text: text}, nil)
}

// ---- pairing ----

// Pair consumes a `vdsb1.…` string: it generates the key pair on this PC, sends only a CSR
// to the VDS and stores the signed certificate. The VDS is authenticated by the CA
// embedded in the pairing string, so a man in the middle cannot take part.
func Pair(ctx context.Context, st *Store, pairing, profileName, rdpHost string, makeDefault bool) (Profile, error) {
	var p Profile
	b, err := proto.DecodePair(pairing)
	if err != nil {
		return p, err
	}
	if fp, err := pki.FingerprintPEM([]byte(b.CA)); err != nil || (b.FP != "" && !strings.EqualFold(fp, b.FP)) {
		return p, errors.New("eşleştirme dizesindeki CA parmak izi uyuşmuyor; dize bozulmuş olabilir")
	}
	tc, err := pki.ClientTLS([]byte(b.CA), nil, nil)
	if err != nil {
		return p, err
	}
	pc := &Client{P: Profile{Hosts: b.Hosts, Port: b.Port}}
	if len(pc.P.Hosts) == 0 {
		return p, errors.New("eşleştirme dizesinde VDS adresi yok (VDS'te 'vdsagent config set public_host <IP>' yapın)")
	}
	pc.hc = &http.Client{Transport: &http.Transport{TLSClientConfig: tc, DialContext: pc.dial, TLSHandshakeTimeout: 15 * time.Second}}
	defer pc.Close()

	key, keyPEM, err := pki.NewClientKey()
	if err != nil {
		return p, err
	}
	host, _ := os.Hostname()
	clientName := pki.SanitizeName(host)
	csr, err := pki.NewCSR(key, clientName)
	if err != nil {
		return p, err
	}
	var pr proto.PairResponse
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := pc.doJSON(ctx, "POST", "/v1/pair", proto.PairRequest{Token: b.Token, CSR: string(csr), Name: clientName}, &pr); err != nil {
		return p, err
	}
	if strings.TrimSpace(pr.CA) != strings.TrimSpace(b.CA) {
		return p, errors.New("VDS beklenmeyen bir CA gönderdi; eşleştirme iptal edildi")
	}
	if profileName == "" {
		profileName = b.Name
	}
	profileName = pki.SanitizeName(profileName)
	p = Profile{Name: profileName, Hosts: b.Hosts, Port: b.Port, ServerName: pr.ServerName, CA: b.CA,
		CAFP: pki.FormatFP(mustFP(b.CA)), Cert: pr.Cert, ClientName: pr.ClientName, RDPHost: rdpHost}
	if err := st.Save(p, keyPEM, makeDefault); err != nil {
		return p, err
	}
	// prove the new profile works before reporting success
	cl, err := New(p, keyPEM)
	if err != nil {
		return p, err
	}
	defer cl.Close()
	if _, err := cl.Ping(ctx); err != nil {
		return p, fmt.Errorf("eşleştirildi ama doğrulama çağrısı başarısız: %w", err)
	}
	return p, nil
}

func mustFP(caPEM string) string {
	fp, _ := pki.FingerprintPEM([]byte(caPEM))
	return fp
}
