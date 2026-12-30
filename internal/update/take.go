package update

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type Opener func(name string) (io.ReadCloser, error)

var ErrCorrupt = errors.New("the downloaded package is corrupted")

const (
	Label        = "version"
	sumsLimit    = 1 << 20
	sigLimit     = 1 << 10
	packageLimit = 256 << 20
)

type downloadError struct{ error }

func (e downloadError) Unwrap() error { return e.error }

func Retryable(err error) bool {
	var failed downloadError
	return errors.As(err, &failed) || errors.Is(err, ErrCorrupt)
}

type downloadReader struct{ io.Reader }

func (r downloadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		return n, downloadError{err}
	}
	return n, err
}

func ReleaseURL(tag string) string { return "https://github.com/" + Repo + "/releases/tag/" + tag }

func Take(open Opener, tag, name, dir string, tick func(done, total int64)) (string, error) {
	m, err := readManifest(open, tag)
	if err != nil {
		return "", err
	}
	want, ok := SumOf(m.sums, name)
	if !ok {
		return "", fmt.Errorf("the release carries no %s", name)
	}
	body, err := open(name)
	if err != nil {
		return "", downloadError{err}
	}
	defer body.Close()
	var total int64
	if sized, ok := body.(interface{ Size() int64 }); ok {
		total = sized.Size()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := writeVerified(path, body, total, want, tick); err != nil {
		return "", err
	}
	return path, nil
}

func writeVerified(path string, body io.Reader, total int64, want string, tick func(int64, int64)) error {
	if total > packageLimit {
		return fmt.Errorf("%w: %s exceeds the download limit", ErrCorrupt, filepath.Base(path))
	}
	return writeAtomic(path, func(f *os.File) error {
		h := sha256.New()
		var dst io.Writer = io.MultiWriter(f, h)
		if tick != nil {
			dst = io.MultiWriter(dst, &ticker{tick: tick, total: total})
		}
		n, err := io.Copy(dst, io.LimitReader(downloadReader{body}, packageLimit+1))
		if err != nil {
			return err
		}
		if n > packageLimit || total > 0 && n != total || hex.EncodeToString(h.Sum(nil)) != want {
			return fmt.Errorf("%w: %s does not match its signed checksum", ErrCorrupt, filepath.Base(path))
		}
		return nil
	})
}

func writeAtomic(path string, write func(*os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.part")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = write(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readAll(open Opener, name string, limit int64) ([]byte, error) {
	body, err := open(name)
	if err != nil {
		return nil, downloadError{err}
	}
	defer body.Close()
	data, err := readLimited(body, limit)
	if err != nil {
		return nil, downloadError{err}
	}
	return data, nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: response exceeds %d bytes", ErrCorrupt, limit)
	}
	return b, err
}

type ticker struct {
	tick  func(done, total int64)
	done  int64
	total int64
}

func (t *ticker) Write(p []byte) (int, error) {
	t.done += int64(len(p))
	t.tick(t.done, t.total)
	return len(p), nil
}
