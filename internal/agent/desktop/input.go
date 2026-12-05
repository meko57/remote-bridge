package desktop

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"vdsbridge/internal/proto"
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove       = 0x0001
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800
	mouseHWheel     = 0x1000
	mouseAbsolute   = 0x8000
	mouseVirtualDsk = 0x4000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004
	keyScancode = 0x0008
)

// input mirrors the Win32 INPUT struct on 64-bit Windows (40 bytes).
type input struct {
	typ uint32
	_   uint32
	u   [32]byte
}

func mouseEvent(dx, dy int32, data uint32, flags uint32) input {
	var in input
	in.typ = inputMouse
	*(*int32)(unsafe.Pointer(&in.u[0])) = dx
	*(*int32)(unsafe.Pointer(&in.u[4])) = dy
	*(*uint32)(unsafe.Pointer(&in.u[8])) = data
	*(*uint32)(unsafe.Pointer(&in.u[12])) = flags
	return in
}

func keyEvent(vk, scan uint16, flags uint32) input {
	var in input
	in.typ = inputKeyboard
	*(*uint16)(unsafe.Pointer(&in.u[0])) = vk
	*(*uint16)(unsafe.Pointer(&in.u[2])) = scan
	*(*uint32)(unsafe.Pointer(&in.u[4])) = flags
	return in
}

func sendInputs(evs []input) error {
	for len(evs) > 0 {
		n := len(evs)
		if n > 256 {
			n = 256
		}
		r, _, err := pSendInput.Call(uintptr(n), uintptr(unsafe.Pointer(&evs[0])), unsafe.Sizeof(input{}))
		if int(r) != n {
			name, ok := inputDesktop()
			if !ok {
				return unavailable("girdi gönderilemedi: kilit ekranı/UAC güvenli masaüstü açık (" + name + ")")
			}
			return unavailable(fmt.Sprintf("girdi gönderilemedi (%d/%d olay): %v — bir yönetici penceresi (UAC) ya da daha yüksek yetkili uygulama odakta olabilir", r, n, err))
		}
		evs = evs[n:]
	}
	return nil
}

func scanOf(vk uint16) uint16 {
	r, _, _ := pMapVirtualKey.Call(uintptr(vk), 0) // MAPVK_VK_TO_VSC
	return uint16(r)
}

func keyDownEv(k key) input {
	f := uint32(0)
	if k.extended {
		f |= keyExtended
	}
	return keyEvent(k.vk, scanOf(k.vk), f)
}

func keyUpEv(k key) input {
	f := uint32(keyUp)
	if k.extended {
		f |= keyExtended
	}
	return keyEvent(k.vk, scanOf(k.vk), f)
}

func parseMods(hold []string) ([]key, error) {
	var out []key
	for _, h := range hold {
		k, err := lookupKey(strings.TrimSpace(h))
		if err != nil || !isModifier(k.vk) {
			return nil, badRequest(fmt.Sprintf("hold: %q bir değiştirici tuş değil (ctrl, shift, alt, win)", h))
		}
		out = append(out, k)
	}
	return out, nil
}

func pressMods(mods []key) error {
	var evs []input
	for _, m := range mods {
		evs = append(evs, keyDownEv(m))
	}
	return sendInputs(evs)
}

func releaseMods(mods []key) {
	var evs []input
	for i := len(mods) - 1; i >= 0; i-- {
		evs = append(evs, keyUpEv(mods[i]))
	}
	_ = sendInputs(evs)
}

func moveTo(x, y int) error {
	pSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y)))
	// also emit a real mouse-move event so applications that listen to input (not just to
	// the cursor position) notice the move
	v := Display().Virtual
	if v.W > 1 && v.H > 1 {
		nx := int32((int64(x-v.X)*65535 + int64(v.W-1)/2) / int64(v.W-1))
		ny := int32((int64(y-v.Y)*65535 + int64(v.H-1)/2) / int64(v.H-1))
		return sendInputs([]input{mouseEvent(nx, ny, 0, mouseMove|mouseAbsolute|mouseVirtualDsk)})
	}
	return nil
}

func buttonFlags(b string) (down, up uint32, err error) {
	switch strings.ToLower(b) {
	case "", "left", "l":
		return mouseLeftDown, mouseLeftUp, nil
	case "right", "r":
		return mouseRightDown, mouseRightUp, nil
	case "middle", "m", "wheel":
		return mouseMiddleDown, mouseMiddleUp, nil
	}
	return 0, 0, badRequest(fmt.Sprintf("bilinmeyen fare düğmesi: %q (left|right|middle)", b))
}

func sleepMs(ms int) {
	if ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
}

type Result struct {
	OK        bool `json:"ok"`
	Performed int  `json:"performed"`
	CursorX   int  `json:"cursor_x"`
	CursorY   int  `json:"cursor_y"`
}

// Input performs the actions in order and stops at the first failure.
func Input(actions []proto.InputAction) (Result, error) {
	return InputContext(context.Background(), actions)
}

// sleepCtx sleeps for ms milliseconds or until ctx is done (returns false then).
func sleepCtx(ctx context.Context, ms int) bool {
	if ms <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// InputContext is Input that stops between actions (and during waits) once ctx is cancelled,
// e.g. when the user pauses the agent from the viewer.
func InputContext(ctx context.Context, actions []proto.InputAction) (Result, error) {
	InitProcess()
	res := Result{}
	if len(actions) == 0 {
		return res, badRequest("actions boş")
	}
	if len(actions) > 200 {
		return res, badRequest("tek istekte en fazla 200 eylem")
	}
	if name, ok := inputDesktop(); !ok {
		return res, unavailable("kilit ekranı/UAC güvenli masaüstü açık (" + name + "); girdi gönderilemez. Önce oturumu açın.")
	}
	for i, a := range actions {
		if ctx.Err() != nil {
			res.CursorX, res.CursorY = cursorPos()
			return res, &proto.OpError{Status: 409, Msg: fmt.Sprintf("iptal edildi: %d eylemden %d tanesi yapıldı", len(actions), res.Performed)}
		}
		if strings.EqualFold(a.Type, "wait") {
			ms := a.DelayMs
			if ms <= 0 {
				ms = 500
			}
			if ms > 30000 {
				ms = 30000
			}
			if !sleepCtx(ctx, ms) {
				res.CursorX, res.CursorY = cursorPos()
				return res, &proto.OpError{Status: 409, Msg: fmt.Sprintf("iptal edildi: %d eylemden %d tanesi yapıldı", len(actions), res.Performed)}
			}
			res.Performed++
			continue
		}
		if err := doAction(a); err != nil {
			res.CursorX, res.CursorY = cursorPos()
			if oe, ok := err.(*proto.OpError); ok {
				return res, &proto.OpError{Status: oe.Status, Msg: fmt.Sprintf("eylem %d (%s): %s", i+1, a.Type, oe.Msg)}
			}
			return res, fmt.Errorf("eylem %d (%s): %w", i+1, a.Type, err)
		}
		res.Performed++
	}
	res.OK = true
	res.CursorX, res.CursorY = cursorPos()
	return res, nil
}

func doAction(a proto.InputAction) error {
	mods, err := parseMods(a.Hold)
	if err != nil {
		return err
	}
	switch strings.ToLower(a.Type) {
	case "wait":
		ms := a.DelayMs
		if ms <= 0 {
			ms = 500
		}
		if ms > 30000 {
			ms = 30000
		}
		sleepMs(ms)
		return nil

	case "move":
		return moveTo(a.X, a.Y)

	case "click", "double_click", "triple_click":
		down, up, err := buttonFlags(a.Button)
		if err != nil {
			return err
		}
		n := a.Clicks
		switch strings.ToLower(a.Type) {
		case "double_click":
			n = 2
		case "triple_click":
			n = 3
		}
		if n <= 0 {
			n = 1
		}
		if n > 5 {
			n = 5
		}
		if err := moveTo(a.X, a.Y); err != nil {
			return err
		}
		sleepMs(30)
		if err := pressMods(mods); err != nil {
			return err
		}
		defer releaseMods(mods)
		for i := 0; i < n; i++ {
			if err := sendInputs([]input{mouseEvent(0, 0, 0, down)}); err != nil {
				return err
			}
			sleepMs(25)
			if err := sendInputs([]input{mouseEvent(0, 0, 0, up)}); err != nil {
				return err
			}
			sleepMs(60)
		}
		return nil

	case "down", "up":
		d, u, err := buttonFlags(a.Button)
		if err != nil {
			return err
		}
		if a.X != 0 || a.Y != 0 {
			if err := moveTo(a.X, a.Y); err != nil {
				return err
			}
		}
		f := d
		if strings.ToLower(a.Type) == "up" {
			f = u
		}
		return sendInputs([]input{mouseEvent(0, 0, 0, f)})

	case "drag":
		d, u, err := buttonFlags(a.Button)
		if err != nil {
			return err
		}
		if err := moveTo(a.X, a.Y); err != nil {
			return err
		}
		sleepMs(80)
		if err := pressMods(mods); err != nil {
			return err
		}
		defer releaseMods(mods)
		if err := sendInputs([]input{mouseEvent(0, 0, 0, d)}); err != nil {
			return err
		}
		sleepMs(80)
		const steps = 12
		for s := 1; s <= steps; s++ {
			x := a.X + (a.X2-a.X)*s/steps
			y := a.Y + (a.Y2-a.Y)*s/steps
			if err := moveTo(x, y); err != nil {
				sendInputs([]input{mouseEvent(0, 0, 0, u)})
				return err
			}
			sleepMs(15)
		}
		sleepMs(80)
		return sendInputs([]input{mouseEvent(0, 0, 0, u)})

	case "scroll":
		amount := a.Amount
		if amount == 0 {
			amount = 3
		}
		if amount < 0 {
			amount = -amount
		}
		if amount > 100 {
			amount = 100
		}
		if a.X != 0 || a.Y != 0 {
			if err := moveTo(a.X, a.Y); err != nil {
				return err
			}
			sleepMs(30)
		}
		var data int32
		flag := uint32(mouseWheel)
		switch strings.ToLower(a.Direction) {
		case "", "down":
			data = -120
		case "up":
			data = 120
		case "right":
			data, flag = 120, mouseHWheel
		case "left":
			data, flag = -120, mouseHWheel
		default:
			return badRequest("direction: up|down|left|right")
		}
		if err := pressMods(mods); err != nil {
			return err
		}
		defer releaseMods(mods)
		for i := 0; i < amount; i++ {
			if err := sendInputs([]input{mouseEvent(0, 0, uint32(data), flag)}); err != nil {
				return err
			}
			sleepMs(20)
		}
		return nil

	case "text":
		return typeText(a.Text)

	case "key":
		chords, err := parseKeys(a.Keys)
		if err != nil {
			return err
		}
		rep := a.Amount
		if rep <= 0 {
			rep = 1
		}
		if rep > 100 {
			rep = 100
		}
		for r := 0; r < rep; r++ {
			for _, c := range chords {
				if err := sendChord(c, mods); err != nil {
					return err
				}
				sleepMs(40)
			}
		}
		return nil
	}
	return badRequest(fmt.Sprintf("bilinmeyen eylem türü: %q (move|click|double_click|triple_click|down|up|drag|scroll|text|key|wait)", a.Type))
}

func sendChord(c chord, extra []key) error {
	var evs []input
	all := append(append([]key(nil), extra...), c.mods...)
	for _, m := range all {
		evs = append(evs, keyDownEv(m))
	}
	evs = append(evs, keyDownEv(c.main), keyUpEv(c.main))
	for i := len(all) - 1; i >= 0; i-- {
		evs = append(evs, keyUpEv(all[i]))
	}
	return sendInputs(evs)
}

// typeText types arbitrary Unicode text (layout independent) using KEYEVENTF_UNICODE.
func typeText(s string) error {
	if s == "" {
		return badRequest("text boş")
	}
	if len(s) > 20000 {
		return badRequest("text çok uzun (>20000 bayt); uzun metinler için vds_clipboard ile panoya yazıp ctrl+v kullanın")
	}
	var evs []input
	flush := func() error {
		if len(evs) == 0 {
			return nil
		}
		err := sendInputs(evs)
		evs = evs[:0]
		sleepMs(5)
		return err
	}
	for _, r := range s {
		switch r {
		case '\r':
			continue
		case '\n':
			evs = append(evs, keyDownEv(namedKeys["enter"]), keyUpEv(namedKeys["enter"]))
		case '\t':
			evs = append(evs, keyDownEv(namedKeys["tab"]), keyUpEv(namedKeys["tab"]))
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				evs = append(evs, keyEvent(0, u, keyUnicode), keyEvent(0, u, keyUnicode|keyUp))
			}
		}
		if len(evs) >= 200 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}
