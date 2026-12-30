package panel

import (
	"errors"
	"golang.org/x/sys/windows"
	"unsafe"
)

type dpapiVault struct{}

func init() { systemVault = dpapiVault{} }

func (dpapiVault) Seal(binding string, data []byte) ([]byte, error) {
	return protectWindows(binding, data, true)
}
func (dpapiVault) Unseal(binding string, data []byte) ([]byte, error) {
	return protectWindows(binding, data, false)
}

func protectWindows(binding string, data []byte, seal bool) ([]byte, error) {
	if len(data) == 0 || binding == "" {
		return nil, errors.New("empty secret")
	}
	extra := []byte(binding)
	entropy := windows.DataBlob{Size: uint32(len(extra)), Data: &extra[0]}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if seal {
		err = windows.CryptProtectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	raw := unsafe.Slice(out.Data, out.Size)
	defer clear(raw)
	return append([]byte(nil), raw...), nil
}
