package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type openFileName struct {
	Size                         uint32
	Owner                        windows.HWND
	Instance                     uintptr
	Filter, CustomFilter         *uint16
	MaxCustomFilter, FilterIndex uint32
	File                         *uint16
	MaxFile                      uint32
	FileTitle                    *uint16
	MaxFileTitle                 uint32
	InitialDir, Title            *uint16
	Flags                        uint32
	Offset, Extension            uint16
	DefaultExt                   *uint16
	Data, Hook                   uintptr
	Template                     *uint16
	Reserved                     uintptr
	ReservedSize, FlagsEx        uint32
}

var pickerLock sync.Mutex

func pickerOwner() windows.HWND {
	h := windows.GetForegroundWindow()
	var pid uint32
	windows.GetWindowThreadProcessId(h, &pid)
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(proc)
	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	exe, err := os.Executable()
	if err != nil || windows.QueryFullProcessImageName(proc, 0, &buf[0], &size) != nil ||
		!strings.EqualFold(exe, windows.UTF16ToString(buf[:size])) {
		return 0
	}
	return h
}

func chooseFile(ext string) (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err == nil {
		defer windows.CoUninitialize()
	}
	dll := windows.NewLazySystemDLL("comdlg32.dll")
	filter := utf16.Encode([]rune("qd (*" + ext + ")\x00*" + ext + "\x00\x00"))
	buf := make([]uint16, 32768)
	opts := openFileName{
		Owner: pickerOwner(), Filter: &filter[0], FilterIndex: 1,
		File: &buf[0], MaxFile: uint32(len(buf)),
		Flags: 0x80000 | 0x1000 | 0x800 | 0x8 | 0x4 | 0x2000000,
	}
	opts.Size = uint32(unsafe.Sizeof(opts))
	ok, _, _ := dll.NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&opts)))
	if ok == 0 {
		code, _, _ := dll.NewProc("CommDlgExtendedError").Call()
		if code != 0 {
			return "", fmt.Errorf("Windows file dialog (0x%X)", code)
		}
		return "", nil
	}
	return windows.UTF16ToString(buf), nil
}

func pickFile(w http.ResponseWriter, r *http.Request) {
	ext := "." + r.PathValue("kind")
	limit := int64(256 << 20)
	switch ext {
	case ".qdr":
		limit = 2 << 20
	case ".db":
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !pickerLock.TryLock() {
		http.Error(w, "file dialog already open", http.StatusConflict)
		return
	}
	defer pickerLock.Unlock()
	path, err := chooseFile(ext)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if path == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !strings.EqualFold(filepath.Ext(path), ext) {
		http.Error(w, "expected "+ext, http.StatusBadRequest)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		http.Error(w, "cannot open file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		http.Error(w, "invalid file size", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("X-QD-Filename", url.PathEscape(info.Name()))
	io.CopyN(w, file, info.Size())
}

func saveBackup(w http.ResponseWriter, r *http.Request) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name, err := writeBackup(dir, r.Body, r.Header.Get("X-QD-SHA256"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, name)
}

func writeBackup(dir string, src io.Reader, sum string) (string, error) {
	if len(sum) != 64 {
		return "", fmt.Errorf("missing backup checksum")
	}
	const max = 256 << 20
	file, err := os.CreateTemp(dir, "qd-network-"+time.Now().Format("2006-01-02_15-04-05")+"-*.db")
	if err != nil {
		return "", err
	}
	path := file.Name()
	saved := false
	defer func() {
		file.Close()
		if !saved {
			os.Remove(path)
		}
	}()
	n, err := io.Copy(file, io.LimitReader(src, max+1))
	if err != nil {
		return "", err
	}
	if n < 512 || n > max {
		return "", fmt.Errorf("invalid backup size")
	}
	if err = file.Sync(); err != nil {
		return "", err
	}
	var magic [16]byte
	if _, err = file.ReadAt(magic[:], 0); err != nil || string(magic[:]) != "SQLite format 3\x00" {
		return "", fmt.Errorf("invalid SQLite file")
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, io.NewSectionReader(file, 0, n)); err != nil {
		return "", err
	}
	if hex.EncodeToString(hash.Sum(nil)) != sum {
		return "", fmt.Errorf("saved backup checksum mismatch")
	}
	if err = file.Close(); err != nil {
		return "", err
	}
	saved = true
	return filepath.Base(path), nil
}
