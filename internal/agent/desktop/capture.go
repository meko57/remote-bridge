package desktop

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"unsafe"

	"vdsbridge/internal/proto"
)

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPels, YPels  int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type cursorInfo struct {
	Size     uint32
	Flags    uint32
	Cursor   uintptr
	PtX, PtY int32
}

type iconInfo struct {
	IsIcon   uint32
	HotX     uint32
	HotY     uint32
	MaskBmp  uintptr
	ColorBmp uintptr
}

const (
	srccopy       = 0x00CC0020
	captureblt    = 0x40000000
	halftone      = 4
	diNormal      = 3
	cursorShowing = 1
)

// Screenshot captures part of the virtual screen. Region is in real (physical) virtual-screen
// coordinates; the image is scaled down so its longest edge is at most MaxEdge.
func Screenshot(a proto.ScreenshotArgs) (proto.ScreenMeta, []byte, error) {
	InitProcess()
	var meta proto.ScreenMeta
	disp := Display()
	area := disp.Virtual
	switch {
	case len(a.Region) == 4:
		area = proto.MonitorInfo{X: a.Region[0], Y: a.Region[1], W: a.Region[2], H: a.Region[3]}
		// clamp to the virtual screen
		vx2, vy2 := disp.Virtual.X+disp.Virtual.W, disp.Virtual.Y+disp.Virtual.H
		if area.X < disp.Virtual.X {
			area.W -= disp.Virtual.X - area.X
			area.X = disp.Virtual.X
		}
		if area.Y < disp.Virtual.Y {
			area.H -= disp.Virtual.Y - area.Y
			area.Y = disp.Virtual.Y
		}
		if area.X+area.W > vx2 {
			area.W = vx2 - area.X
		}
		if area.Y+area.H > vy2 {
			area.H = vy2 - area.Y
		}
	case a.Monitor > 0:
		if a.Monitor > len(disp.Monitors) {
			return meta, nil, badRequest(fmt.Sprintf("monitor %d yok (1..%d)", a.Monitor, len(disp.Monitors)))
		}
		area = disp.Monitors[a.Monitor-1]
	}
	if area.W <= 0 || area.H <= 0 {
		if disp.Virtual.W <= 0 {
			return meta, nil, unavailable("ekran alanı alınamadı: masaüstü oturumu bağlı değil (oturum kopuk olabilir; vds_wake çalıştırın)")
		}
		return meta, nil, badRequest("region ekran dışında veya boş")
	}

	maxEdge := a.MaxEdge
	if maxEdge <= 0 {
		maxEdge = 1568
	}
	if maxEdge < 100 {
		maxEdge = 100
	}
	if maxEdge > 8192 {
		maxEdge = 8192
	}
	scale := 1.0
	if long := math.Max(float64(area.W), float64(area.H)); long > float64(maxEdge) {
		scale = float64(maxEdge) / long
	}
	dw := int(math.Round(float64(area.W) * scale))
	dh := int(math.Round(float64(area.H) * scale))
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}

	hdcScreen, _, _ := pGetDC.Call(0)
	if hdcScreen == 0 {
		return meta, nil, unavailable("ekran DC alınamadı")
	}
	defer pReleaseDC.Call(0, hdcScreen)
	hdcMem, _, _ := pCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return meta, nil, unavailable("bellek DC oluşturulamadı")
	}
	defer pDeleteDC.Call(hdcMem)

	bmi := bitmapInfo{Header: bitmapInfoHeader{
		Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(dw), Height: -int32(dh), Planes: 1, BitCount: 32,
	}}
	var bits unsafe.Pointer
	hbm, _, _ := pCreateDIBSection.Call(hdcScreen, uintptr(unsafe.Pointer(&bmi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if hbm == 0 || bits == nil {
		return meta, nil, unavailable("DIB oluşturulamadı (bellek yetersiz olabilir)")
	}
	defer pDeleteObject.Call(hbm)
	old, _, _ := pSelectObject.Call(hdcMem, hbm)
	defer pSelectObject.Call(hdcMem, old)

	var ok uintptr
	if dw == area.W && dh == area.H {
		ok, _, _ = pBitBlt.Call(hdcMem, 0, 0, uintptr(dw), uintptr(dh), hdcScreen, uintptr(int32(area.X)), uintptr(int32(area.Y)), srccopy|captureblt)
	} else {
		pSetStretchBltMode.Call(hdcMem, halftone)
		pSetBrushOrgEx.Call(hdcMem, 0, 0, 0)
		ok, _, _ = pStretchBlt.Call(hdcMem, 0, 0, uintptr(dw), uintptr(dh), hdcScreen,
			uintptr(int32(area.X)), uintptr(int32(area.Y)), uintptr(int32(area.W)), uintptr(int32(area.H)), srccopy|captureblt)
	}
	if ok == 0 {
		return meta, nil, unavailable("ekran kopyalanamadı (BitBlt başarısız; oturum kilitli veya kopuk olabilir)")
	}
	cx, cy := cursorPos()
	if a.Cursor {
		drawCursor(hdcMem, area, scale, cx, cy)
	}
	pGdiFlush.Call()

	px := unsafe.Slice((*byte)(bits), dw*dh*4)
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for i := 0; i < dw*dh; i++ {
		img.Pix[4*i+0] = px[4*i+2]
		img.Pix[4*i+1] = px[4*i+1]
		img.Pix[4*i+2] = px[4*i+0]
		img.Pix[4*i+3] = 255
	}

	meta = proto.ScreenMeta{
		Width: dw, Height: dh, OrigWidth: area.W, OrigHeight: area.H, Scale: float64(dw) / float64(area.W),
		Left: area.X, Top: area.Y, CursorX: cx, CursorY: cy,
	}
	if name, reachable := inputDesktop(); reachable {
		meta.Desktop = name
	} else {
		meta.Desktop = "Winlogon"
		meta.Warning = "Kilit ekranı/UAC güvenli masaüstü açık: bu ekran kontrol edilemez. Oturum açın veya UAC istemini yerelde onaylayın."
	}
	if isBlank(img) {
		meta.Blank = true
		if meta.Warning == "" {
			meta.Warning = "Görüntü tek renk (siyah). Oturum RDP'den kopuk olabilir (vds_wake ile konsola bağlayın), ekran kapalı olabilir ya da kilit ekranı açıktır."
		}
	}

	var buf bytes.Buffer
	switch a.Format {
	case "jpeg", "jpg":
		q := a.Quality
		if q <= 0 || q > 100 {
			q = 80
		}
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return meta, nil, err
		}
		meta.Mime = "image/jpeg"
	default:
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, img); err != nil {
			return meta, nil, err
		}
		meta.Mime = "image/png"
	}
	return meta, buf.Bytes(), nil
}

func drawCursor(hdc uintptr, area proto.MonitorInfo, scale float64, cx, cy int) {
	ci := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.Flags&cursorShowing == 0 || ci.Cursor == 0 {
		return
	}
	var ii iconInfo
	hx, hy := 0, 0
	if r, _, _ := pGetIconInfo.Call(ci.Cursor, uintptr(unsafe.Pointer(&ii))); r != 0 {
		hx, hy = int(ii.HotX), int(ii.HotY)
		if ii.MaskBmp != 0 {
			pDeleteObject.Call(ii.MaskBmp)
		}
		if ii.ColorBmp != 0 {
			pDeleteObject.Call(ii.ColorBmp)
		}
	}
	x := int(math.Round(float64(cx-area.X)*scale)) - hx
	y := int(math.Round(float64(cy-area.Y)*scale)) - hy
	pDrawIconEx.Call(hdc, uintptr(int32(x)), uintptr(int32(y)), ci.Cursor, 0, 0, 0, 0, diNormal)
}

// isBlank reports whether a sparse sample of the image is a single colour.
func isBlank(img *image.RGBA) bool {
	b := img.Bounds()
	if b.Dx() == 0 || b.Dy() == 0 {
		return true
	}
	first := img.RGBAAt(0, 0)
	const grid = 48
	for gy := 0; gy < grid; gy++ {
		for gx := 0; gx < grid; gx++ {
			x := gx * (b.Dx() - 1) / (grid - 1)
			y := gy * (b.Dy() - 1) / (grid - 1)
			if img.RGBAAt(x, y) != first {
				return false
			}
		}
	}
	return true
}
