package desktop

import (
	"errors"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

func openClipboard(hwnd uintptr) error {
	var last error = errors.New("pano başka bir uygulama tarafından kullanılıyor")
	for i := 0; i < 25; i++ {
		if r, _, _ := pOpenClipboard.Call(hwnd); r != 0 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return unavailable(last.Error())
}

// ClipboardGet returns the clipboard text ("" if it holds no text).
func ClipboardGet() (string, error) {
	InitProcess()
	var text string
	var gerr error
	if err := onUI(func() {
		if err := openClipboard(uiHwnd); err != nil {
			gerr = err
			return
		}
		defer pCloseClipboard.Call()
		if r, _, _ := pIsClipboardFormat.Call(cfUnicodeText); r == 0 {
			return
		}
		h, _, _ := pGetClipboardData.Call(cfUnicodeText)
		if h == 0 {
			return
		}
		size, _, _ := pGlobalSize.Call(h)
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 {
			return
		}
		defer pGlobalUnlock.Call(h)
		n := int(size) / 2
		if n > 16<<20 {
			n = 16 << 20
		}
		u := unsafe.Slice((*uint16)(ptrOf(p)), n)
		end := 0
		for end < len(u) && u[end] != 0 {
			end++
		}
		text = string(utf16.Decode(u[:end]))
	}); err != nil {
		return "", err
	}
	return text, gerr
}

// ClipboardSet replaces the clipboard content with text.
func ClipboardSet(text string) error {
	InitProcess()
	u := utf16.Encode([]rune(text))
	u = append(u, 0)
	var gerr error
	if err := onUI(func() {
		if err := openClipboard(uiHwnd); err != nil {
			gerr = err
			return
		}
		defer pCloseClipboard.Call()
		if r, _, _ := pEmptyClipboard.Call(); r == 0 {
			gerr = unavailable("pano temizlenemedi")
			return
		}
		h, _, _ := pGlobalAlloc.Call(gmemMoveable, uintptr(len(u)*2))
		if h == 0 {
			gerr = unavailable("pano belleği ayrılamadı")
			return
		}
		p, _, _ := pGlobalLock.Call(h)
		if p == 0 {
			pGlobalFree.Call(h)
			gerr = unavailable("pano belleği kilitlenemedi")
			return
		}
		copy(unsafe.Slice((*uint16)(ptrOf(p)), len(u)), u)
		pGlobalUnlock.Call(h)
		if r, _, _ := pSetClipboardData.Call(cfUnicodeText, h); r == 0 {
			pGlobalFree.Call(h)
			gerr = unavailable("pano verisi ayarlanamadı")
		}
	}); err != nil {
		return err
	}
	return gerr
}

// ptrOf converts a foreign (non-Go) address returned by the OS into an unsafe.Pointer.
func ptrOf(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
