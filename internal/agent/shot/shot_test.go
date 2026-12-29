package shot

import (
	"bytes"
	"image/jpeg"
	"image/png"
	"testing"

	"vdsbridge/internal/proto"
)

func paint(w, h int, c byte) (*proto.ScreenMeta, func() ([]byte, *proto.ScreenMeta, error), *proto.ScreenshotArgs) {
	a := &proto.ScreenshotArgs{Format: "jpeg", Quality: 70}
	m := &proto.ScreenMeta{Width: w, Height: h}
	return m, func() ([]byte, *proto.ScreenMeta, error) {
		img := NewImage(w, h)
		for i := range img.Pix {
			img.Pix[i] = c
			if i%4 == 3 {
				img.Pix[i] = 255
			}
		}
		meta := *m
		b, err := Encode(*a, &meta, img)
		return b, &meta, err
	}, a
}

func TestEncodeUnchanged(t *testing.T) {
	_, take, a := paint(64, 40, 90)
	b, m, err := take()
	if err != nil || len(b) == 0 || m.Hash == "" || m.Unchanged || m.Mime != "image/jpeg" {
		t.Fatalf("ilk kare: %d bayt %+v %v", len(b), m, err)
	}
	if img, err := jpeg.Decode(bytes.NewReader(b)); err != nil || img.Bounds().Dx() != 64 || img.Bounds().Dy() != 40 {
		t.Fatalf("jpeg: %v", err)
	}
	a.IfHash = m.Hash
	b2, m2, err := take()
	if err != nil || b2 != nil || !m2.Unchanged || m2.Hash != m.Hash {
		t.Fatalf("aynı kare yeniden gönderildi: %d bayt %+v %v", len(b2), m2, err)
	}
	// the same pixels in another quality or format are another picture for the caller
	a.Quality = 40
	if b, m, _ := take(); len(b) == 0 || m.Unchanged {
		t.Fatal("kalite değişince yeni görüntü gerekir")
	}
	a.Quality, a.Format = 70, "png"
	b, m, _ = take()
	if m.Unchanged || m.Mime != "image/png" {
		t.Fatalf("biçim değişince yeni görüntü gerekir: %+v", m)
	}
	if _, err := png.Decode(bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeSeesOnePixel(t *testing.T) {
	a := proto.ScreenshotArgs{Format: "jpeg"}
	img := NewImage(300, 200)
	clear(img.Pix)
	var m proto.ScreenMeta
	first, _ := Encode(a, &m, img)
	keep := append([]byte(nil), first...)
	a.IfHash = m.Hash
	img = NewImage(300, 200)
	clear(img.Pix)
	img.Pix[4*(150*300+299)] = 1
	m = proto.ScreenMeta{}
	if b, err := Encode(a, &m, img); err != nil || len(b) == 0 || m.Unchanged {
		t.Fatalf("tek piksellik değişiklik kaçtı: %+v %v", m, err)
	}
	if !bytes.Equal(first, keep) {
		t.Fatal("önceki yanıtın baytları yeniden kullanılan tampona yazılmış")
	}
}

// Buffers are reused between sizes; a smaller picture must not carry rows of a bigger one.
func TestReuseAcrossSizes(t *testing.T) {
	for _, d := range [][2]int{{200, 100}, {40, 30}, {120, 90}, {200, 100}} {
		_, take, a := paint(d[0], d[1], 10)
		a.Format = "png"
		b, _, err := take()
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil || img.Bounds().Dx() != d[0] || img.Bounds().Dy() != d[1] {
			t.Fatalf("%v: %v %v", d, img.Bounds(), err)
		}
		if r, _, _, _ := img.At(d[0]-1, d[1]-1).RGBA(); r>>8 != 10 {
			t.Fatalf("%v: son piksel %d", d, r>>8)
		}
	}
}
