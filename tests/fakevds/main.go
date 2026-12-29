// fakevds is a test rig, not a product: it starts a real agent server (real mTLS, real activity feed,
// real pause switch) on 127.0.0.1 whose "desktop" is a synthetic picture drawn in memory, pairs a
// temporary client profile with it and, unless told otherwise, plays a "Claude" that clicks, types
// and runs commands through the real API. It exists so that the app's live view can be checked without
// looking at anybody's real screen.
//
//	go run ./tests/fakevds            # prints the client home to use with the app or vdsctl-dev
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"vdsbridge/internal/agent"
	"vdsbridge/internal/agent/ops"
	"vdsbridge/internal/agent/shot"
	"vdsbridge/internal/client"
	"vdsbridge/internal/proto"
)

const realW, realH = 1920, 1080

// ---- the synthetic desktop ----

type desk struct {
	mu     sync.Mutex
	curX   int
	curY   int
	typed  []int    // widths (in real px) of text lines typed into the notepad
	marks  [][2]int // last clicks, drawn as small squares
	term   int      // lines in the terminal window
	saved  bool
	dragTo *[2]int
}

func (d *desk) apply(a proto.InputAction) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch a.Type {
	case "move":
		d.curX, d.curY = a.X, a.Y
	case "click", "double_click", "triple_click":
		d.curX, d.curY = a.X, a.Y
		d.marks = append(d.marks, [2]int{a.X, a.Y})
		if len(d.marks) > 3 {
			d.marks = d.marks[1:]
		}
		if a.X >= 720 && a.X <= 900 && a.Y >= 580 && a.Y <= 624 {
			d.saved = true
		}
	case "drag":
		d.curX, d.curY = a.X2, a.Y2
	case "scroll":
		if a.X != 0 || a.Y != 0 {
			d.curX, d.curY = a.X, a.Y
		}
	case "text":
		n := len([]rune(a.Text))
		d.typed = append(d.typed, 40+n*9)
		if len(d.typed) > 9 {
			d.typed = d.typed[1:]
		}
	}
}

func fill(img *image.RGBA, s float64, x, y, w, h int, c color.RGBA) {
	r := image.Rect(int(float64(x)*s), int(float64(y)*s), int(float64(x+w)*s), int(float64(y+h)*s))
	draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src)
}

func (d *desk) render(width int) (*image.RGBA, proto.ScreenMeta) {
	if width <= 0 || width > realW {
		width = realW
	}
	s := float64(width) / realW
	h := int(float64(realH) * s)
	img := image.NewRGBA(image.Rect(0, 0, width, h))
	d.mu.Lock()
	defer d.mu.Unlock()
	fill(img, s, 0, 0, realW, realH, color.RGBA{0x1d, 0x3b, 0x66, 255})
	fill(img, s, 0, 540, realW, 540, color.RGBA{0x16, 0x2d, 0x50, 255})
	// desktop icons
	for i := 0; i < 4; i++ {
		fill(img, s, 40, 40+i*110, 56, 56, color.RGBA{0xe9, 0xc4, 0x6a, 255})
		fill(img, s, 34, 102+i*110, 68, 8, color.RGBA{0xdd, 0xe3, 0xee, 255})
	}
	// notepad
	fill(img, s, 180, 120, 760, 520, color.RGBA{0xff, 0xff, 0xff, 255})
	fill(img, s, 180, 120, 760, 36, color.RGBA{0x2b, 0x6c, 0xd8, 255})
	fill(img, s, 900, 126, 30, 24, color.RGBA{0xd9, 0x3a, 0x37, 255})
	for i, w := range d.typed {
		fill(img, s, 204, 180+i*30, w, 12, color.RGBA{0x55, 0x5b, 0x66, 255})
	}
	btn := color.RGBA{0x2f, 0x9e, 0x68, 255}
	if d.saved {
		btn = color.RGBA{0x1d, 0x6f, 0x47, 255}
	}
	fill(img, s, 720, 580, 180, 44, btn)
	fill(img, s, 750, 598, 120, 8, color.RGBA{0xe8, 0xf6, 0xee, 255})
	// terminal
	fill(img, s, 1000, 260, 700, 440, color.RGBA{0x01, 0x24, 0x56, 255})
	fill(img, s, 1000, 260, 700, 32, color.RGBA{0x30, 0x34, 0x3c, 255})
	for i := 0; i < d.term && i < 12; i++ {
		fill(img, s, 1020, 312+i*28, 180+((i*97)%380), 10, color.RGBA{0xcc, 0xcc, 0xcc, 255})
	}
	// click marks
	for _, m := range d.marks {
		fill(img, s, m[0]-5, m[1]-5, 10, 10, color.RGBA{0xff, 0x5a, 0x4f, 255})
	}
	// taskbar
	fill(img, s, 0, 1032, realW, 48, color.RGBA{0x10, 0x14, 0x18, 255})
	fill(img, s, 8, 1038, 36, 36, color.RGBA{0x3b, 0x82, 0xf6, 255})
	for i := 0; i < 3; i++ {
		fill(img, s, 70+i*52, 1040, 36, 32, color.RGBA{0x4a, 0x52, 0x60, 255})
	}
	fill(img, s, 1780, 1044, 110, 20, color.RGBA{0x8d, 0x97, 0xa8, 255})
	meta := proto.ScreenMeta{Width: width, Height: h, OrigWidth: realW, OrigHeight: realH, Scale: s, CursorX: d.curX, CursorY: d.curY, Desktop: "Default"}
	return img, meta
}

// ---- backend: scripted desktop, real exec/jobs/files ----

type backend struct {
	*ops.Local
	d *desk
}

func (b *backend) Ensure(context.Context, time.Duration) error { return nil }
func (b *backend) Status() proto.HelperStatus {
	return proto.HelperStatus{Mode: "helper", Ready: true, Session: 2, User: `FAKEVDS\demo`, Elevated: true}
}

func decode(args, v any) {
	raw, _ := json.Marshal(args)
	_ = json.Unmarshal(raw, v)
}

func (b *backend) Call(ctx context.Context, op string, args any, data []byte) (json.RawMessage, []byte, error) {
	switch op {
	case "screenshot":
		var a proto.ScreenshotArgs
		decode(args, &a)
		width := realW
		if a.MaxEdge > 0 && a.MaxEdge < realW {
			width = a.MaxEdge
		}
		img, meta := b.d.render(width)
		data, err := shot.Encode(a, &meta, img)
		if err != nil {
			return nil, nil, err
		}
		raw, _ := json.Marshal(meta)
		return raw, data, nil
	case "input":
		var r proto.InputRequest
		decode(args, &r)
		for _, a := range r.Actions {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
			b.d.apply(a)
		}
		return json.RawMessage(`{"ok":true}`), nil, nil
	case "windows":
		raw, _ := json.Marshal([]proto.WindowInfo{{HWND: 4242, Title: "Not Defteri", PID: 77, X: 180, Y: 120, W: 760, H: 520, Foreground: true}})
		return raw, nil, nil
	case "clipboard_get":
		raw, _ := json.Marshal(proto.ClipboardRequest{Text: ""})
		return raw, nil, nil
	case "clipboard_set", "window_action":
		return json.RawMessage(`{"ok":true}`), nil, nil
	}
	return b.Local.Call(ctx, op, args, data)
}

type sess struct{ b *backend }

func (s sess) Status() proto.SessionStatus {
	return proto.SessionStatus{Helper: s.b.Status(), Console: 2, Sessions: []proto.SessionEntry{{ID: 2, Station: "Console", State: "active", User: `FAKEVDS\demo`}}}
}
func (s sess) AttachConsole() error { return nil }

// ---- the pretend agent: plays Claude through the real API ----

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func claude(ctx context.Context, c *client.Client, dir string, d *desk, gap, rest time.Duration) {
	step := func(name string, fn func() error) bool {
		err := fn()
		if err != nil {
			if client.IsCode(err, "paused") {
				fmt.Printf("[claude] %s: DURDURULDU (423) — bekliyor\n", name)
				return pause(ctx, 4*time.Second)
			}
			fmt.Printf("[claude] %s: %v\n", name, err)
		}
		return pause(ctx, gap)
	}
	in := func(a ...proto.InputAction) func() error {
		return func() error { _, err := c.Input(ctx, a); return err }
	}
	for ctx.Err() == nil {
		steps := []struct {
			name string
			fn   func() error
		}{
			{"screenshot", func() error { _, _, err := c.Screenshot(ctx, proto.ScreenshotArgs{MaxEdge: 1280}); return err }},
			{"move", in(proto.InputAction{Type: "move", X: 400, Y: 300})},
			{"click text", in(proto.InputAction{Type: "click", X: 400, Y: 300})},
			{"type", in(proto.InputAction{Type: "text", Text: "Merhaba! Bu satir Claude tarafindan yazildi."})},
			{"key", in(proto.InputAction{Type: "key", Keys: "ctrl+s"})},
			{"click save", in(proto.InputAction{Type: "click", X: 810, Y: 602})},
			{"double click", in(proto.InputAction{Type: "double_click", X: 1300, Y: 480})},
			{"right click", in(proto.InputAction{Type: "click", X: 1500, Y: 420, Button: "right"})},
			{"drag", in(proto.InputAction{Type: "drag", X: 1010, Y: 270, X2: 1400, Y2: 620})},
			{"scroll", in(proto.InputAction{Type: "scroll", X: 560, Y: 400, Direction: "down", Amount: 5})},
			{"batch", in(
				proto.InputAction{Type: "click", X: 600, Y: 220},
				proto.InputAction{Type: "text", Text: "ikinci satir"},
				proto.InputAction{Type: "key", Keys: "Enter"},
				proto.InputAction{Type: "wait", DelayMs: 400},
				proto.InputAction{Type: "click", X: 810, Y: 602},
			)},
			{"exec", func() error {
				d.mu.Lock()
				d.term += 3
				d.mu.Unlock()
				_, err := c.Exec(ctx, proto.ExecRequest{Command: "Get-Date -Format o", TimeoutSec: 30})
				return err
			}},
			{"ls", func() error { _, err := c.FsList(ctx, dir); return err }},
			{"ls hata", func() error { _, err := c.FsList(ctx, filepath.Join(dir, "yok-boyle-bir-klasor")); return err }},
			{"windows", func() error { _, err := c.Windows(ctx); return err }},
			{"screenshot 2", func() error { _, _, err := c.Screenshot(ctx, proto.ScreenshotArgs{MaxEdge: 1280}); return err }},
		}
		for _, s := range steps {
			if !step(s.name, s.fn) {
				return
			}
		}
		fmt.Println("[claude] tur bitti; dinleniyor:", rest)
		if !pause(ctx, rest) {
			return
		}
	}
}

func main() {
	noScript := flag.Bool("no-script", false, "'Claude' oynamasın; yalnızca ajan çalışsın")
	long := flag.Bool("long", false, "'Claude' yalnızca uzun süren tek bir komut çalıştırsın")
	gap := flag.Duration("gap", 1600*time.Millisecond, "betikteki adımlar arası bekleme")
	rest := flag.Duration("rest", 25*time.Second, "betiğin her turundan sonraki mola")
	dirFlag := flag.String("dir", "", "çalışma klasörü (varsayılan: geçici)")
	flag.Parse()

	root := *dirFlag
	if root == "" {
		var err error
		if root, err = os.MkdirTemp("", "fakevds-"); err != nil {
			log.Fatal(err)
		}
		defer os.RemoveAll(root)
	}
	home, storeDir, work := filepath.Join(root, "agent"), filepath.Join(root, "client"), filepath.Join(root, "work")
	for _, p := range []string{home, storeDir, work} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			log.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(work, "notlar.txt"), []byte("deneme"), 0o600)

	dk := &desk{curX: 960, curY: 540}
	be := &backend{Local: &ops.Local{D: ops.New(work, 0)}, d: dk}
	srv, err := agent.NewServer(agent.Options{Home: home, Backend: be, Sess: sess{be}, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	done := make(chan struct{})
	go func() { _ = srv.ServeListener(ctx, ln); close(done) }()

	_, b, err := agent.MakePairBundle(home, 5*time.Minute, []string{"127.0.0.1"})
	if err != nil {
		log.Fatal(err)
	}
	b.Port = ln.Addr().(*net.TCPAddr).Port
	ps, err := proto.EncodePair(b)
	if err != nil {
		log.Fatal(err)
	}
	st := client.OpenStore(storeDir)
	if _, err := client.Pair(ctx, st, ps, "fake-vds", "", true); err != nil {
		log.Fatalf("pair: %v", err)
	}
	fmt.Println("FAKEVDS HAZIR")
	fmt.Println("VDSBRIDGE_CLIENT_HOME=" + storeDir)
	fmt.Println("profil: fake-vds   agent home:", home)
	if !*noScript {
		c, err := st.Open("fake-vds")
		if err != nil {
			log.Fatal(err)
		}
		c.Source = "mcp"
		if *long {
			go c.Exec(ctx, proto.ExecRequest{Command: "Start-Sleep 600", TimeoutSec: 900})
		} else {
			go claude(ctx, c, work, dk, *gap, *rest)
		}
	}
	<-ctx.Done()
	srv.Close()
	<-done
}
