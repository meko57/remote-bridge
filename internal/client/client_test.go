package client_test

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
)

type env struct {
	srv   *agent.Server
	home  string
	port  int
	store *client.Store
}

func start(t *testing.T) *env {
	t.Helper()
	home := t.TempDir()
	srv, err := agent.NewServer(agent.Options{Home: home, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.ServeListener(ctx, ln); close(done) }()
	t.Cleanup(func() { cancel(); <-done; srv.Close() })
	return &env{srv: srv, home: home, port: ln.Addr().(*net.TCPAddr).Port, store: client.OpenStore(t.TempDir())}
}

// pairingString mirrors what `vdsagent pair` prints, with the test listener's port.
func (e *env) pairingString(t *testing.T) string {
	t.Helper()
	_, b, err := agent.MakePairBundle(e.home, 5*time.Minute, []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	b.Port = e.port
	s, err := proto.EncodePair(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *env) paired(t *testing.T) *client.Client {
	t.Helper()
	if _, err := client.Pair(context.Background(), e.store, e.pairingString(t), "test-vds", "", true); err != nil {
		t.Fatalf("Pair: %v", err)
	}
	c, err := e.store.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func pattern(n int) []byte {
	b := make([]byte, n)
	x := uint32(88172645)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	return b
}

func TestPairStoreAndAPI(t *testing.T) {
	e := start(t)
	ctx := context.Background()
	pairing := e.pairingString(t)

	p, err := client.Pair(ctx, e.store, pairing, "", "", true)
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if p.Name == "" || p.ClientName == "" || p.CAFP == "" || len(p.Hosts) != 1 {
		t.Fatalf("profil eksik: %+v", p)
	}
	// the private key must be DPAPI-encrypted on disk, never PEM
	keys, _ := filepath.Glob(filepath.Join(e.store.Dir, "keys", "*.key"))
	if len(keys) != 1 {
		t.Fatalf("anahtar dosyaları: %v", keys)
	}
	raw, _ := os.ReadFile(keys[0])
	if bytes.Contains(raw, []byte("PRIVATE KEY")) {
		t.Fatal("özel anahtar düz metin saklanmış")
	}
	prof, _ := os.ReadFile(filepath.Join(e.store.Dir, "profiles.json"))
	if bytes.Contains(prof, []byte("PRIVATE KEY")) {
		t.Fatal("profiles.json özel anahtar içeriyor")
	}

	// the same pairing string cannot be used twice
	if _, err := client.Pair(ctx, e.store, pairing, "ikinci", "", false); err == nil {
		t.Fatal("eşleştirme dizesi ikinci kez kullanılabildi")
	}

	c, err := e.store.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pr, err := c.Ping(ctx)
	if err != nil || !pr.OK || pr.Client != p.ClientName {
		t.Fatalf("Ping: %+v %v", pr, err)
	}
	info, err := c.Info(ctx)
	if err != nil || info.Hostname == "" {
		t.Fatalf("Info: %+v %v", info, err)
	}
	res, err := c.Exec(ctx, proto.ExecRequest{Command: "Write-Output 'tamam çğ'", TimeoutSec: 60})
	if err != nil || !strings.Contains(res.Stdout, "tamam çğ") || res.ExitCode != 0 {
		t.Fatalf("Exec: %+v %v", res, err)
	}

	// revoked on the VDS → clear error on the client
	if n := e.srv.Clients.Remove(p.ClientName); n != 1 {
		t.Fatalf("Remove = %d", n)
	}
	if _, err := c.Ping(ctx); !client.IsCode(err, "revoked") {
		t.Fatalf("iptal sonrası beklenen 'revoked', gelen: %v", err)
	}

	// profile management
	list, def, _ := e.store.List()
	if len(list) != 1 || def != p.Name {
		t.Fatalf("liste: %+v def=%q", list, def)
	}
	if err := e.store.Remove(p.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Get(""); err == nil {
		t.Fatal("silinen profil hâlâ bulunuyor")
	}
	if left, _ := filepath.Glob(filepath.Join(e.store.Dir, "keys", "*.key")); len(left) != 0 {
		t.Fatalf("anahtar dosyası silinmedi: %v", left)
	}
}

func TestPairRejectsBadInput(t *testing.T) {
	e := start(t)
	ctx := context.Background()
	if _, err := client.Pair(ctx, e.store, "rastgele", "", "", false); err == nil {
		t.Fatal("geçersiz dize kabul edildi")
	}
	s := e.pairingString(t)
	b, _ := proto.DecodePair(s)
	b.Token = "yanlis-jeton"
	bad, _ := proto.EncodePair(b)
	if _, err := client.Pair(ctx, e.store, bad, "", "", false); err == nil {
		t.Fatal("yanlış jeton kabul edildi")
	}
	// tampered CA: fingerprint must not match
	b, _ = proto.DecodePair(s)
	b.FP = strings.Repeat("ab", 32)
	tam, _ := proto.EncodePair(b)
	if _, err := client.Pair(ctx, e.store, tam, "", "", false); err == nil || !strings.Contains(err.Error(), "parmak izi") {
		t.Fatalf("CA parmak izi kontrolü yok: %v", err)
	}
	if list, _, _ := e.store.List(); len(list) != 0 {
		t.Fatalf("başarısız eşleştirme profil bıraktı: %+v", list)
	}
}

func TestUploadDownloadFile(t *testing.T) {
	e := start(t)
	c := e.paired(t)
	ctx := context.Background()
	work := t.TempDir()

	src := filepath.Join(work, "kaynak.bin")
	data := pattern(3<<20 + 123)
	os.WriteFile(src, data, 0o644)
	remote := filepath.Join(work, "uzak", "kaynak.bin")

	var calls int32
	var lastDone int64
	res, err := c.Upload(ctx, src, remote, client.TransferOpts{ChunkSize: 1 << 20, Progress: func(d, tot int64) {
		atomic.AddInt32(&calls, 1)
		lastDone = d
	}})
	if err != nil || res.Size != int64(len(data)) || res.SHA256 == "" {
		t.Fatalf("Upload: %+v %v", res, err)
	}
	if calls != 4 || lastDone != int64(len(data)) {
		t.Fatalf("parça sayısı/ilerleme: calls=%d last=%d", calls, lastDone)
	}
	if got, _ := os.ReadFile(remote); !bytes.Equal(got, data) {
		t.Fatal("uzak içerik farklı")
	}
	// existing target needs overwrite
	if _, err := c.Upload(ctx, src, remote, client.TransferOpts{}); !client.IsCode(err, "exists") {
		t.Fatalf("üzerine yazma koruması: %v", err)
	}
	if _, err := c.Upload(ctx, src, remote, client.TransferOpts{Overwrite: true}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}

	// empty file
	empty := filepath.Join(work, "bos.txt")
	os.WriteFile(empty, nil, 0o644)
	if r, err := c.Upload(ctx, empty, filepath.Join(work, "uzak", "bos.txt"), client.TransferOpts{}); err != nil || r.Size != 0 {
		t.Fatalf("boş dosya: %+v %v", r, err)
	}
	if st, _ := os.Stat(filepath.Join(work, "uzak", "bos.txt")); st == nil {
		t.Fatal("boş dosya oluşmadı")
	}

	// resume: a partial file already sits on the VDS
	remote2 := filepath.Join(work, "uzak", "devam.bin")
	half := len(data) / 2
	os.WriteFile(remote2+".vdspart", data[:half], 0o644)
	res, err = c.Upload(ctx, src, remote2, client.TransferOpts{ChunkSize: 1 << 20})
	if err != nil || res.Resumed != int64(half) {
		t.Fatalf("devam eden yükleme: %+v %v", res, err)
	}
	if got, _ := os.ReadFile(remote2); !bytes.Equal(got, data) {
		t.Fatal("devam sonrası içerik farklı")
	}
	// resume from a corrupted partial → one automatic restart from zero
	remote3 := filepath.Join(work, "uzak", "bozuk-parca.bin")
	os.WriteFile(remote3+".vdspart", bytes.Repeat([]byte{0xEE}, half), 0o644)
	res, err = c.Upload(ctx, src, remote3, client.TransferOpts{ChunkSize: 1 << 20})
	if err != nil {
		t.Fatalf("bozuk parça sonrası yeniden başlama: %v", err)
	}
	if got, _ := os.ReadFile(remote3); !bytes.Equal(got, data) {
		t.Fatal("bozuk parçadan sonra içerik farklı")
	}

	// download, into an existing directory (keeps remote name)
	dl := filepath.Join(work, "indirilen")
	os.MkdirAll(dl, 0o755)
	dr, err := c.Download(ctx, remote, dl, client.TransferOpts{})
	if err != nil || dr.Path != filepath.Join(dl, "kaynak.bin") || dr.SHA256 != res.SHA256 {
		t.Fatalf("Download: %+v %v", dr, err)
	}
	if got, _ := os.ReadFile(dr.Path); !bytes.Equal(got, data) {
		t.Fatal("indirilen içerik farklı")
	}
	if _, err := c.Download(ctx, remote, dl, client.TransferOpts{}); err == nil {
		t.Fatal("yerel dosyanın üzerine overwrite olmadan yazıldı")
	}
	// resume download from a good partial, then from a corrupted one
	for _, corrupt := range []bool{false, true} {
		target := filepath.Join(work, "dl-devam.bin")
		os.Remove(target)
		part := append([]byte(nil), data[:700000]...)
		if corrupt {
			part[1000] ^= 0xFF
		}
		os.WriteFile(target+".vdspart", part, 0o644)
		if _, err := c.Download(ctx, remote, target, client.TransferOpts{}); err != nil {
			t.Fatalf("indirme devamı (bozuk=%v): %v", corrupt, err)
		}
		if got, _ := os.ReadFile(target); !bytes.Equal(got, data) {
			t.Fatalf("indirme devamı içeriği farklı (bozuk=%v)", corrupt)
		}
	}
	if _, err := c.Download(ctx, filepath.Join(work, "yok.bin"), filepath.Join(work, "x"), client.TransferOpts{}); !client.IsCode(err, "not_found") {
		t.Fatalf("olmayan dosya: %v", err)
	}
}

func TestUploadDownloadDirectory(t *testing.T) {
	e := start(t)
	c := e.paired(t)
	ctx := context.Background()
	work := t.TempDir()

	src := filepath.Join(work, "proje")
	os.MkdirAll(filepath.Join(src, "src", "içerik"), 0o755)
	os.WriteFile(filepath.Join(src, "README.md"), []byte("merhaba"), 0o644)
	os.WriteFile(filepath.Join(src, "src", "içerik", "şarkı.txt"), []byte("çğıöşü"), 0o644)

	remote := filepath.Join(work, "uzak-proje")
	r, err := c.Upload(ctx, src, remote, client.TransferOpts{})
	if err != nil || !r.IsDir || r.Files != 2 {
		t.Fatalf("klasör yükleme: %+v %v", r, err)
	}
	if b, _ := os.ReadFile(filepath.Join(remote, "src", "içerik", "şarkı.txt")); string(b) != "çğıöşü" {
		t.Fatalf("uzak içerik: %q", b)
	}
	if _, err := c.Upload(ctx, src, remote, client.TransferOpts{}); !client.IsCode(err, "exists") {
		t.Fatalf("klasör çakışması: %v", err)
	}

	back := filepath.Join(work, "geri")
	d, err := c.Download(ctx, remote, back, client.TransferOpts{})
	if err != nil || !d.IsDir || d.Files != 2 {
		t.Fatalf("klasör indirme: %+v %v", d, err)
	}
	if b, _ := os.ReadFile(filepath.Join(back, "README.md")); string(b) != "merhaba" {
		t.Fatalf("indirilen klasör içeriği: %q", b)
	}
}

func TestExecBackgroundJobViaClient(t *testing.T) {
	e := start(t)
	c := e.paired(t)
	ctx := context.Background()
	res, err := c.Exec(ctx, proto.ExecRequest{Command: "Write-Output 'bitti'; Start-Sleep -Milliseconds 300", Background: true})
	if err != nil || res.JobID == "" {
		t.Fatalf("arka plan: %+v %v", res, err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		ji, err := c.JobStatus(ctx, res.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if ji.State != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("iş bitmedi")
		}
		time.Sleep(150 * time.Millisecond)
	}
	jo, err := c.JobOutput(ctx, res.JobID, 0, 0)
	if err != nil || !strings.Contains(jo.Output, "bitti") {
		t.Fatalf("çıktı: %+v %v", jo, err)
	}
	if err := c.JobKill(ctx, res.JobID); err == nil {
		t.Log("bitmiş işe kill hata vermedi (kabul edilebilir)")
	}
}

func TestUnreachableHostError(t *testing.T) {
	e := start(t)
	c := e.paired(t)
	// point a copy of the profile at a closed port
	p := c.P
	p.Port = 1
	key, err := e.store.LoadKey(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := client.New(p, key)
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := bad.Ping(ctx); err == nil || !client.IsCode(err, "unreachable") {
		t.Fatalf("beklenen 'unreachable', gelen: %v", err)
	}
}
