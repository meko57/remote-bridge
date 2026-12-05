package desktop

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type key struct {
	vk       uint16
	extended bool
}

var namedKeys = map[string]key{
	"enter": {0x0D, false}, "return": {0x0D, false}, "tab": {0x09, false}, "esc": {0x1B, false}, "escape": {0x1B, false},
	"space": {0x20, false}, "backspace": {0x08, false}, "bksp": {0x08, false},
	"delete": {0x2E, true}, "del": {0x2E, true}, "insert": {0x2D, true}, "ins": {0x2D, true},
	"home": {0x24, true}, "end": {0x23, true}, "pageup": {0x21, true}, "pgup": {0x21, true},
	"pagedown": {0x22, true}, "pgdn": {0x22, true},
	"up": {0x26, true}, "down": {0x28, true}, "left": {0x25, true}, "right": {0x27, true},
	"ctrl": {0x11, false}, "control": {0x11, false}, "lctrl": {0xA2, false}, "rctrl": {0xA3, true},
	"shift": {0x10, false}, "lshift": {0xA0, false}, "rshift": {0xA1, false},
	"alt": {0x12, false}, "lalt": {0xA4, false}, "ralt": {0xA5, true}, "altgr": {0xA5, true},
	"win": {0x5B, true}, "windows": {0x5B, true}, "super": {0x5B, true}, "meta": {0x5B, true}, "cmd": {0x5B, true}, "lwin": {0x5B, true}, "rwin": {0x5C, true},
	"menu": {0x5D, true}, "apps": {0x5D, true},
	"capslock": {0x14, false}, "numlock": {0x90, true}, "scrolllock": {0x91, false},
	"printscreen": {0x2C, true}, "prtsc": {0x2C, true}, "pause": {0x13, false},
	"plus": {0xBB, false}, "equals": {0xBB, false}, "minus": {0xBD, false}, "comma": {0xBC, false}, "period": {0xBE, false},
	"slash": {0xBF, false}, "backslash": {0xDC, false}, "semicolon": {0xBA, false}, "quote": {0xDE, false},
	"bracketleft": {0xDB, false}, "bracketright": {0xDD, false}, "grave": {0xC0, false}, "backtick": {0xC0, false},
	"volumeup": {0xAF, false}, "volumedown": {0xAE, false}, "volumemute": {0xAD, false},
	"num0": {0x60, false}, "num1": {0x61, false}, "num2": {0x62, false}, "num3": {0x63, false}, "num4": {0x64, false},
	"num5": {0x65, false}, "num6": {0x66, false}, "num7": {0x67, false}, "num8": {0x68, false}, "num9": {0x69, false},
	"multiply": {0x6A, false}, "add": {0x6B, false}, "subtract": {0x6D, false}, "decimal": {0x6E, false}, "divide": {0x6F, true},
}

func init() {
	for i := 1; i <= 24; i++ {
		namedKeys[fmt.Sprintf("f%d", i)] = key{uint16(0x70 + i - 1), false}
	}
}

type chord struct {
	mods []key // modifiers pressed first (shift added implicitly for shifted characters)
	main key
}

// parseKeys turns "ctrl+shift+t", "enter", "alt+f4 ctrl+v" into chords.
func parseKeys(spec string) ([]chord, error) {
	fields := strings.Fields(spec)
	if len(fields) == 0 {
		return nil, badRequest("keys boş")
	}
	var out []chord
	for _, f := range fields {
		parts := strings.Split(f, "+")
		// "ctrl++" style: a trailing empty piece means the '+' character itself
		if strings.HasSuffix(f, "++") {
			parts = append(strings.Split(strings.TrimSuffix(f, "++"), "+"), "plus")
		}
		var c chord
		for i, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				return nil, badRequest(fmt.Sprintf("geçersiz tuş birleşimi: %q ('+' tuşu için 'plus' yazın)", f))
			}
			k, err := lookupKey(p)
			if err != nil {
				return nil, err
			}
			if i < len(parts)-1 {
				if !isModifier(k.vk) {
					return nil, badRequest(fmt.Sprintf("%q bir değiştirici tuş değil (%q içinde)", p, f))
				}
				c.mods = append(c.mods, k)
				continue
			}
			if isCtrlAltDel(parts) {
				return nil, badRequest("ctrl+alt+del SendInput ile gönderilemez (güvenli dikkat dizisi); uzak masaüstünde Başlat menüsünü veya 'ctrl+shift+esc' (Görev Yöneticisi) kullanın")
			}
			c.main = k
		}
		out = append(out, c)
	}
	return out, nil
}

func isCtrlAltDel(parts []string) bool {
	if len(parts) != 3 {
		return false
	}
	has := func(n string) bool {
		for _, p := range parts {
			if strings.EqualFold(p, n) {
				return true
			}
		}
		return false
	}
	return has("ctrl") && has("alt") && (has("del") || has("delete"))
}

func isModifier(vk uint16) bool {
	switch vk {
	case 0x10, 0x11, 0x12, 0x5B, 0x5C, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5:
		return true
	}
	return false
}

func lookupKey(name string) (key, error) {
	l := strings.ToLower(name)
	if k, ok := namedKeys[l]; ok {
		return k, nil
	}
	if utf8.RuneCountInString(name) == 1 {
		r, _ := utf8.DecodeRuneInString(name)
		switch {
		case r >= 'a' && r <= 'z':
			return key{uint16('A' + (r - 'a')), false}, nil
		case r >= 'A' && r <= 'Z':
			return key{uint16(r), false}, nil
		case r >= '0' && r <= '9':
			return key{uint16(r), false}, nil
		}
		if r < 0x10000 {
			v, _, _ := pVkKeyScan.Call(uintptr(r))
			if vk := uint16(v & 0xFF); int16(v) != -1 && vk != 0xFF {
				return key{vk, false}, nil
			}
		}
	}
	return key{}, badRequest(fmt.Sprintf("bilinmeyen tuş: %q", name))
}
