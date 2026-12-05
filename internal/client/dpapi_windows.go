package client

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var dpapiEntropy = []byte("vdsbridge/client-key/v1")

const cryptProtectUIForbidden = 0x1

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func takeBlob(out windows.DataBlob) []byte {
	if out.Data == nil {
		return nil
	}
	b := make([]byte, out.Size)
	copy(b, unsafe.Slice(out.Data, out.Size))
	windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return b
}

// Protect encrypts data for the current Windows user (DPAPI). Other users and other
// machines cannot decrypt it.
func Protect(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("şifrelenecek veri boş")
	}
	var out windows.DataBlob
	if err := windows.CryptProtectData(blob(data), nil, blob(dpapiEntropy), 0, nil, cryptProtectUIForbidden, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}

// Unprotect reverses Protect for the same Windows user.
func Unprotect(data []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(data), nil, blob(dpapiEntropy), 0, nil, cryptProtectUIForbidden, &out); err != nil {
		return nil, err
	}
	return takeBlob(out), nil
}
