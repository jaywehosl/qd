package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

var Assets = map[string]bool{
	"qd-client-windows-amd64.exe":  true,
	"qd-client-linux-amd64.tar.gz": true,
	"qd-android-arm64.apk":         true,
	Checksums:                      true,
	Signature:                      true,
}

type Shelf struct {
	Dir    string
	Client *http.Client
	Target func() string
	Log    func(format string, args ...any)

	pending singleflight.Group
	prune   sync.Mutex
}

type manifest struct {
	sums, sig []byte
}

var errChanged = errors.New("the target release changed")

func (s *Shelf) current(tag string) bool {
	return ValidTag(tag) && (s.Target == nil || s.Target() == tag)
}

func (s *Shelf) Serve(w http.ResponseWriter, r *http.Request, tag, name string) {
	if s == nil || s.Target == nil || !Assets[name] || !s.current(tag) {
		http.NotFound(w, r)
		return
	}
	file, err := s.open(r.Context(), tag, name)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(err, errChanged) || errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		s.say("update     %s/%s is not on the shelf: %v", tag, name, err)
		http.Error(w, "the node could not fetch this update", http.StatusBadGateway)
		return
	}
	defer file.Close()
	if !s.current(tag) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, name, time.Time{}, file)
}

type metadataReader struct{ *bytes.Reader }

func (metadataReader) Close() error { return nil }

func (s *Shelf) open(ctx context.Context, tag, name string) (io.ReadSeekCloser, error) {
	m, err := s.release(ctx, tag)
	if err != nil {
		return nil, err
	}
	switch name {
	case Checksums:
		return metadataReader{bytes.NewReader(m.sums)}, nil
	case Signature:
		return metadataReader{bytes.NewReader(m.sig)}, nil
	}
	if err := s.asset(ctx, tag, name, m); err != nil {
		return nil, err
	}
	return os.Open(filepath.Join(s.Dir, tag, name))
}

func (s *Shelf) shared(ctx context.Context, key string, fn func(context.Context) (any, error)) (any, error) {
	result := s.pending.DoChan(key, func() (any, error) {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		return fn(work)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		return r.Val, r.Err
	}
}

func (s *Shelf) release(ctx context.Context, tag string) (manifest, error) {
	v, err := s.shared(ctx, tag, func(ctx context.Context) (any, error) {
		dir := filepath.Join(s.Dir, tag)
		local := func(name string) (io.ReadCloser, error) { return os.Open(filepath.Join(dir, name)) }
		s.prune.Lock()
		m, err := readManifest(local, tag)
		s.prune.Unlock()
		if err == nil {
			return m, nil
		}
		remote := func(name string) (io.ReadCloser, error) {
			rsp, err := s.get(ctx, tag, name)
			if err != nil {
				return nil, err
			}
			return rsp.Body, nil
		}
		err = s.retry(ctx, tag, func() error {
			var err error
			m, err = readManifest(remote, tag)
			return err
		})
		if err != nil {
			return nil, err
		}
		s.prune.Lock()
		defer s.prune.Unlock()
		if !s.current(tag) {
			return nil, errChanged
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
		for name, data := range map[string][]byte{Checksums: m.sums, Signature: m.sig} {
			err := writeAtomic(filepath.Join(dir, name), func(f *os.File) error {
				_, err := f.Write(data)
				return err
			})
			if err != nil {
				return nil, err
			}
		}
		return m, nil
	})
	if err != nil {
		return manifest{}, err
	}
	return v.(manifest), nil
}

func readManifest(open Opener, tag string) (manifest, error) {
	sums, err := readAll(open, Checksums, sumsLimit)
	if err != nil {
		return manifest{}, err
	}
	sig, err := readAll(open, Signature, sigLimit)
	if err != nil {
		return manifest{}, err
	}
	if err = verifyRelease(tag, sums, sig); err != nil {
		return manifest{}, err
	}
	return manifest{sums, sig}, nil
}

func matchesFile(path, want string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, packageLimit+1))
	return err == nil && n <= packageLimit && hex.EncodeToString(h.Sum(nil)) == want
}

func (s *Shelf) asset(ctx context.Context, tag, name string, m manifest) error {
	want, ok := SumOf(m.sums, name)
	if !ok {
		return os.ErrNotExist
	}
	_, err := s.shared(ctx, tag+"/"+name+"/"+want, func(ctx context.Context) (any, error) {
		path := filepath.Join(s.Dir, tag, name)
		if matchesFile(path, want) {
			return nil, nil
		}
		err := s.retry(ctx, tag, func() error {
			rsp, err := s.get(ctx, tag, name)
			if err != nil {
				return err
			}
			defer rsp.Body.Close()
			return writeVerified(path, rsp.Body, rsp.ContentLength, want, nil)
		})
		if err == nil {
			s.say("update     %s/%s verified and cached", tag, name)
		}
		return nil, err
	})
	return err
}

func (s *Shelf) Stock(tag string) {
	if s == nil || !s.current(tag) {
		return
	}
	ctx := context.Background()
	m, err := s.release(ctx, tag)
	if err != nil {
		s.say("update     %s could not be stocked: %v", tag, err)
		return
	}
	complete := true
	for name := range Assets {
		if name == Checksums || name == Signature {
			continue
		}
		if _, ok := SumOf(m.sums, name); !ok {
			continue
		}
		if !s.current(tag) {
			return
		}
		if err := s.asset(ctx, tag, name, m); err != nil {
			s.say("update     %s/%s could not be stocked: %v", tag, name, err)
			complete = false
		}
	}
	if !complete {
		return
	}
	s.prune.Lock()
	defer s.prune.Unlock()
	old, _ := os.ReadDir(s.Dir)
	for _, e := range old {
		if e.IsDir() && e.Name() != tag && ValidTag(e.Name()) {
			if !s.current(tag) {
				return
			}
			if err := os.RemoveAll(filepath.Join(s.Dir, e.Name())); err != nil {
				s.say("update     cleanup %s: %v", e.Name(), err)
			}
		}
	}
}

func (s *Shelf) say(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

func (s *Shelf) retry(ctx context.Context, tag string, fn func() error) error {
	for attempt := 0; ; attempt++ {
		if !s.current(tag) {
			return errChanged
		}
		err := fn()
		if err == nil || attempt == 2 || !Retryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
}

func (s *Shelf) get(ctx context.Context, tag, name string) (*http.Response, error) {
	hc := s.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	url := "https://github.com/" + Repo + "/releases/download/" + tag + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	rsp, err := hc.Do(req)
	if err != nil {
		return nil, downloadError{err}
	}
	if rsp.StatusCode != http.StatusOK {
		rsp.Body.Close()
		return nil, downloadError{fmt.Errorf("%s: %s", url, rsp.Status)}
	}
	return rsp, nil
}

func SumOf(checksums []byte, name string) (string, bool) {
	lines := bufio.NewScanner(bytes.NewReader(checksums))
	for lines.Scan() {
		sum, file, ok := strings.Cut(strings.TrimSpace(lines.Text()), " ")
		if ok && strings.TrimPrefix(strings.TrimSpace(file), "*") == name {
			return sum, true
		}
	}
	return "", false
}
