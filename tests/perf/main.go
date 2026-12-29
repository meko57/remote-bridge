// perf measures how fast and how heavy a build of the agent and the live view is: it starts the given
// vdsagent.exe in `run` mode on 127.0.0.1 with a temporary home, talks to it through the real client
// and reports latencies, bytes on the wire and the agent's own CPU time and memory. Nothing is
// installed. Screen captures are only counted and dropped; they are never stored or shown.
//
//	go run ./tests/perf -agent dist\vdsagent.exe
package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
	"vdsbridge/internal/viewer"
)

// ---- a TCP forwarder that counts what the agent sends ----

type counter struct{ down, up atomic.Int64 }

func (c *counter) serve(ln net.Listener, target string) {
	for {
		in, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				return
			}
			go func() { io.Copy(&tap{out, &c.up}, in); out.Close() }()
			io.Copy(&tap{in, &c.down}, out)
			in.Close()
		}()
	}
}

type tap struct {
	w io.Writer
	n *atomic.Int64
}

func (t *tap) Write(p []byte) (int, error) { n, err := t.w.Write(p); t.n.Add(int64(n)); return n, err }

// ---- process counters ----

type memEx2 struct {
	cb, faults                                   uint32
	peakWS, ws, qppp, qpp, qpnp, qnp, pf, peakPf uintptr
	private, privateWS                           uintptr
	shared                                       uint64
}

var getMem = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

func cpuOf(h windows.Handle) time.Duration {
	var c, e, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &e, &k, &u) != nil {
		return 0
	}
	d := func(f windows.Filetime) time.Duration {
		return time.Duration((int64(f.HighDateTime)<<32 | int64(f.LowDateTime)) * 100)
	}
	return d(k) + d(u)
}

func memOf(h windows.Handle) (privateWS float64) {
	m := memEx2{}
	m.cb = uint32(unsafe.Sizeof(m))
	getMem.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.cb))
	return float64(m.privateWS) / (1 << 20)
}

func median(n int, f func() error) string {
	v := make([]time.Duration, n)
	for i := range v {
		t0 := time.Now()
		if err := f(); err != nil {
			return "hata: " + err.Error()
		}
		v[i] = time.Since(t0)
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return fmt.Sprintf("%7.1f ms", float64(v[n/2].Microseconds())/1000)
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	agentExe := flag.String("agent", `dist\vdsagent.exe`, "ölçülecek vdsagent.exe")
	secs := flag.Int("secs", 12, "canlı izleme ölçümünün süresi (sn)")
	fake := flag.String("fake", "", "bunun yerine bir fakevds.exe ölç: ekranı hiç değişmeyen bir VDS, yalnızca canlı izleme")
	only := flag.String("only", "", "yalnızca adında bu geçen süreleri ölç (ör. görüntü, klasör)")
	n := flag.Int("n", 0, "süre başına örnek sayısı (0 = uygun olan)")
	flag.Parse()
	if *fake != "" {
		measureFake(*fake, *secs)
		return
	}
	root, err := os.MkdirTemp("", "vb-perf-")
	must(err)
	defer os.RemoveAll(root)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	addr := l.Addr().String()
	l.Close()
	env := append(os.Environ(), "VDSBRIDGE_HOME="+filepath.Join(root, "agent"))
	ag := exec.Command(*agentExe, "run", "--listen", addr)
	ag.Env = env
	must(ag.Start())
	defer func() { ag.Process.Kill(); ag.Wait() }()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(ag.Process.Pid))
	must(err)
	for i := 0; ; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		} else if i > 100 {
			log.Fatal("ajan açılmadı")
		}
		time.Sleep(50 * time.Millisecond)
	}
	var cnt counter
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	go cnt.serve(pl, addr)
	pc := exec.Command(*agentExe, "pair", "--host", "127.0.0.1", "--port", fmt.Sprint(pl.Addr().(*net.TCPAddr).Port))
	pc.Env = env
	out, err := pc.CombinedOutput()
	must(err)
	code := regexp.MustCompile(`vdsb1\.[A-Za-z0-9_\-]+`).FindString(string(out))
	st := client.OpenStore(filepath.Join(root, "client"))
	ctx := context.Background()
	_, err = client.Pair(ctx, st, code, "perf", "", true)
	must(err)
	c, err := st.Open("perf")
	must(err)
	c.Source = "mcp"

	row := func(name string, times int, f func() error) {
		if !strings.Contains(name, *only) {
			return
		}
		if *n > 0 {
			times = *n
		}
		fmt.Printf("%-34s %s\n", name, median(times, f))
	}
	fmt.Printf("ajan bellek, başlangıç            %7.1f MB\n", memOf(h))
	row("ping", 60, func() error { _, err := c.Ping(ctx); return err })
	shot := func(a proto.ScreenshotArgs) func() error {
		return func() error { _, _, err := c.Screenshot(ctx, a); return err }
	}
	row("ekran görüntüsü, png 1568 (Claude)", 15, shot(proto.ScreenshotArgs{MaxEdge: 1568, Format: "png", Cursor: true}))
	row("ekran görüntüsü, jpeg 1280", 15, shot(proto.ScreenshotArgs{MaxEdge: 1280, Format: "jpeg", Quality: 70}))
	ex := func(sh, cmd string) func() error {
		return func() error { _, err := c.Exec(ctx, proto.ExecRequest{Shell: sh, Command: cmd}); return err }
	}
	row("komut, cmd", 7, ex("cmd", "echo 1"))
	row("komut, powershell", 5, ex("", "1"))

	// transfers: one big file, and a folder of text plus already compressed files
	data := make([]byte, 64<<20)
	rand.New(rand.NewSource(1)).Read(data)
	big := filepath.Join(root, "big.bin")
	must(os.WriteFile(big, data, 0o600))
	dir := filepath.Join(root, "dir")
	must(os.MkdirAll(dir, 0o700))
	for i := 0; i < 8; i++ {
		must(os.WriteFile(filepath.Join(dir, fmt.Sprintf("foto%d.jpg", i)), data[i<<22:(i+1)<<22], 0o600))
		must(os.WriteFile(filepath.Join(dir, fmt.Sprintf("kod%d.txt", i)), bytes.Repeat([]byte("satır "+strings.Repeat("abc ", i+3)+"\n"), 60000), 0o600))
	}
	ow := client.TransferOpts{Overwrite: true}
	row("dosya yükleme, 64 MB", 3, func() error { _, err := c.Upload(ctx, big, filepath.Join(root, "r", "big.bin"), ow); return err })
	row("dosya indirme, 64 MB", 3, func() error {
		_, err := c.Download(ctx, filepath.Join(root, "r", "big.bin"), filepath.Join(root, "l", "big.bin"), ow)
		return err
	})
	row("klasör yükleme, 16 dosya", 3, func() error { _, err := c.Upload(ctx, dir, filepath.Join(root, "r", "dir"), ow); return err })
	row("klasör indirme, 16 dosya", 3, func() error {
		_, err := c.Download(ctx, filepath.Join(root, "r", "dir"), filepath.Join(root, "l", "dir"), ow)
		return err
	})
	if *only != "" {
		return
	}
	fmt.Printf("ajan bellek, işlemlerden sonra    %7.1f MB\n", memOf(h))
	time.Sleep(17 * time.Second)
	fmt.Printf("ajan bellek, 17 sn sonra          %7.1f MB\n", memOf(h))
	row("sakinlikten sonra ilk görüntü", 1, shot(proto.ScreenshotArgs{MaxEdge: 1568, Format: "png", Cursor: true}))

	vc, err := st.Open("perf")
	must(err)
	liveView(vc, h, &cnt, *secs, func() { c.FsList(ctx, root) })
}

// measureFake watches the synthetic, motionless desktop of tests/fakevds.
func measureFake(exe string, secs int) {
	dir, err := os.MkdirTemp("", "vb-perf-")
	must(err)
	defer os.RemoveAll(dir)
	fv := exec.Command(exe, "-no-script", "-dir", dir)
	out, err := fv.StdoutPipe()
	must(err)
	must(fv.Start())
	defer func() { fv.Process.Kill(); fv.Wait() }()
	for sc := bufio.NewScanner(out); sc.Scan() && !strings.HasPrefix(sc.Text(), "profil:"); {
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(fv.Process.Pid))
	must(err)
	st := client.OpenStore(filepath.Join(dir, "client"))
	p, err := st.Get("")
	must(err)
	key, err := st.LoadKey(p.Name)
	must(err)
	var cnt counter
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	go cnt.serve(ln, net.JoinHostPort("127.0.0.1", fmt.Sprint(p.Port)))
	p.Port = ln.Addr().(*net.TCPAddr).Port
	vc, err := client.New(p, key)
	must(err)
	c, err := client.New(p, key)
	must(err)
	c.Source = "mcp"
	liveView(vc, h, &cnt, secs, func() { c.FsList(context.Background(), dir) })
}

// liveView runs the live view exactly as the app does, with one page connected, and measures what it
// costs the agent (process h) while nothing happens and while Claude makes a light call every second.
func liveView(vc *client.Client, h windows.Handle, cnt *counter, secs int, call func()) {
	vc.Source = "viewer"
	v, err := viewer.New(viewer.Options{Client: vc, Name: "perf"})
	must(err)
	vln, err := v.Listen(0)
	must(err)
	vctx, stop := context.WithCancel(context.Background())
	defer stop()
	go v.Run(vctx, vln)
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar}
	r, err := hc.Get(v.URL())
	must(err)
	r.Body.Close()
	base := "http://" + vln.Addr().String()
	es, err := hc.Get(base + "/api/events")
	must(err)
	var frames atomic.Int64
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := es.Body.Read(buf)
			if bytes.Contains(buf[:n], []byte("event: frame")) {
				frames.Add(1)
			}
			if err != nil {
				return
			}
		}
	}()
	time.Sleep(2 * time.Second)
	phase := func(name string, fn func(stop <-chan struct{})) {
		f0, b0, c0 := frames.Load(), cnt.down.Load(), cpuOf(h)
		q := make(chan struct{})
		if fn != nil {
			go fn(q)
		}
		t0 := time.Now()
		time.Sleep(time.Duration(secs) * time.Second)
		s := time.Since(t0).Seconds()
		close(q)
		fmt.Printf("%s  işlemci %%%5.2f   veri %8.1f KB/sn   kare olayı %3d   ajan bellek %5.1f MB\n", name,
			100*(cpuOf(h)-c0).Seconds()/s, float64(cnt.down.Load()-b0)/1024/s, frames.Load()-f0, memOf(h))
	}
	phase("izleme, boşta        ", nil)
	phase("izleme, Claude çalışırken", func(q <-chan struct{}) { // light calls that keep the view in its fast mode
		for {
			select {
			case <-q:
				return
			case <-time.After(time.Second):
				call()
			}
		}
	})
}
