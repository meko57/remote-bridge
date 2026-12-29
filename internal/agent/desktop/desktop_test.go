package desktop

import (
	"bytes"
	"image/jpeg"
	"image/png"
	"testing"
	"unsafe"

	"vdsbridge/internal/proto"
)

// These tests only read state (screen geometry, a capture that is decoded and discarded,
// the window list). They never send input and never touch the clipboard.

func TestInputStructSize(t *testing.T) {
	if got := unsafe.Sizeof(input{}); got != 40 {
		t.Fatalf("INPUT boyutu %d, 40 olmalı", got)
	}
	m := mouseEvent(-5, 7, 120, mouseWheel)
	if *(*int32)(unsafe.Pointer(&m.u[0])) != -5 || *(*uint32)(unsafe.Pointer(&m.u[12])) != mouseWheel {
		t.Fatal("MOUSEINPUT alanları yanlış yerde")
	}
	k := keyEvent(0x41, 0x1E, keyUp)
	if *(*uint16)(unsafe.Pointer(&k.u[0])) != 0x41 || *(*uint32)(unsafe.Pointer(&k.u[4])) != keyUp {
		t.Fatal("KEYBDINPUT alanları yanlış yerde")
	}
}

func TestParseKeys(t *testing.T) {
	cs, err := parseKeys("ctrl+shift+t alt+F4 enter")
	if err != nil || len(cs) != 3 {
		t.Fatalf("parseKeys: %v %v", cs, err)
	}
	if len(cs[0].mods) != 2 || cs[0].main.vk != 'T' {
		t.Fatalf("ctrl+shift+t: %+v", cs[0])
	}
	if cs[1].main.vk != 0x73 || len(cs[1].mods) != 1 || cs[1].mods[0].vk != 0x12 {
		t.Fatalf("alt+F4: %+v", cs[1])
	}
	if cs[2].main.vk != 0x0D {
		t.Fatalf("enter: %+v", cs[2])
	}
	if cs, err := parseKeys("ctrl++"); err != nil || cs[0].main.vk != 0xBB {
		t.Fatalf("ctrl++: %+v %v", cs, err)
	}
	if cs, err := parseKeys("win+r"); err != nil || cs[0].mods[0].vk != 0x5B || cs[0].main.vk != 'R' {
		t.Fatalf("win+r: %+v %v", cs, err)
	}
	for _, bad := range []string{"", "ctrl+alt+del", "nonsense", "a+b", "ctrl+"} {
		if _, err := parseKeys(bad); err == nil {
			t.Errorf("%q kabul edildi", bad)
		} else if _, ok := err.(*proto.OpError); !ok {
			t.Errorf("%q: OpError bekleniyordu: %T", bad, err)
		}
	}
	if _, err := parseMods([]string{"ctrl", "shift"}); err != nil {
		t.Fatal(err)
	}
	if _, err := parseMods([]string{"enter"}); err == nil {
		t.Fatal("enter değiştirici olarak kabul edildi")
	}
}

func TestDisplayAndScreenshot(t *testing.T) {
	d := Display()
	if d.Virtual.W <= 0 || d.Virtual.H <= 0 || len(d.Monitors) == 0 {
		t.Skipf("bu oturumda masaüstü yok: %+v", d)
	}
	meta, data, err := Screenshot(proto.ScreenshotArgs{MaxEdge: 400, Format: "png", Cursor: true})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("PNG çözülemedi: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != meta.Width || b.Dy() != meta.Height || max(meta.Width, meta.Height) > 400 || meta.Mime != "image/png" {
		t.Fatalf("meta/görüntü uyuşmuyor: %+v %v", meta, b)
	}
	if meta.OrigWidth != d.Virtual.W || meta.OrigHeight != d.Virtual.H || meta.Left != d.Virtual.X {
		t.Fatalf("yakalanan alan sanal ekranla uyuşmuyor: %+v vs %+v", meta, d.Virtual)
	}
	if meta.Scale <= 0 || meta.Scale > 1 {
		t.Fatalf("scale: %v", meta.Scale)
	}

	// region + jpeg + monitor selection
	m := d.Monitors[0]
	meta, data, err = Screenshot(proto.ScreenshotArgs{Region: []int{m.X, m.Y, 200, 120}, Format: "jpeg", Quality: 70, MaxEdge: 1568})
	if err != nil {
		t.Fatal(err)
	}
	if meta.Width != 200 || meta.Height != 120 || meta.Scale != 1 || meta.Mime != "image/jpeg" {
		t.Fatalf("bölge meta: %+v", meta)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("JPEG çözülemedi: %v", err)
	}
	if _, _, err := Screenshot(proto.ScreenshotArgs{Monitor: len(d.Monitors) + 1}); err == nil {
		t.Fatal("olmayan monitör kabul edildi")
	} else if oe, ok := err.(*proto.OpError); !ok || oe.Status != 400 {
		t.Fatalf("hata türü: %T %v", err, err)
	}
	if _, _, err := Screenshot(proto.ScreenshotArgs{Region: []int{d.Virtual.X + d.Virtual.W + 50, 0, 10, 10}}); err == nil {
		t.Fatal("ekran dışı bölge kabul edildi")
	}
}

func TestWindowsListAndErrors(t *testing.T) {
	ws := Windows()
	for _, w := range ws {
		if w.HWND == 0 || w.Title == "" {
			t.Fatalf("geçersiz pencere kaydı: %+v", w)
		}
	}
	if err := WindowAction(proto.WindowActionRequest{HWND: 1, Action: "focus"}); err == nil {
		t.Fatal("olmayan pencere için hata bekleniyordu")
	}
	if len(ws) > 0 {
		if err := WindowAction(proto.WindowActionRequest{HWND: ws[0].HWND, Action: "dans"}); err == nil {
			t.Fatal("bilinmeyen eylem kabul edildi")
		}
	}
}

func TestInputValidation(t *testing.T) {
	// all of these fail validation before any event is sent
	cases := []proto.InputAction{
		{Type: "click", Button: "yan"},
		{Type: "key", Keys: "ctrl+alt+del"},
		{Type: "scroll", Direction: "yana"},
		{Type: "dans"},
		{Type: "click", Hold: []string{"enter"}},
	}
	for _, a := range cases {
		if _, err := Input([]proto.InputAction{a}); err == nil {
			t.Errorf("%+v kabul edildi", a)
		}
	}
	if _, err := Input(nil); err == nil {
		t.Error("boş eylem listesi kabul edildi")
	}
}

func TestToRGBA(t *testing.T) {
	src := []byte{1, 2, 3, 0, 0xfe, 0x80, 0x01, 0x77, 0, 0, 0xff, 0} // blue, green, red, unused
	want := []byte{3, 2, 1, 255, 0x01, 0x80, 0xfe, 255, 0xff, 0, 0, 255}
	got := make([]byte, len(src))
	toRGBA(got, src)
	if string(got) != string(want) {
		t.Fatalf("%v, %v olmalı", got, want)
	}
}
