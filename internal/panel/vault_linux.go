package panel

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"time"
)

type desktopVault struct{ tool string }

func (v desktopVault) Drop(data []byte) {
	if len(data) <= 36 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exec.CommandContext(ctx, v.tool, "clear", "application", "qd", "key", string(data[:36])).Run()
}

func init() {
	if runtime.GOOS != "linux" || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return
	}
	if path, err := exec.LookPath("secret-tool"); err == nil {
		systemVault = desktopVault{path}
	}
}

func (v desktopVault) key(id string, create bool) (cipher.AEAD, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	attr := []string{"application", "qd", "key", id}
	var key []byte
	if create {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		encoded := base64.StdEncoding.AppendEncode(nil, key)
		defer clear(encoded)
		cmd := exec.CommandContext(ctx, v.tool, append([]string{"store", "--label=qd SSH"}, attr...)...)
		cmd.Stdin = bytes.NewReader(encoded)
		if err := cmd.Run(); err != nil {
			clear(key)
			return nil, err
		}
	} else {
		out, err := exec.CommandContext(ctx, v.tool, append([]string{"lookup"}, attr...)...).Output()
		defer clear(out)
		if err != nil {
			return nil, err
		}
		key, err = base64.StdEncoding.AppendDecode(nil, bytes.TrimSpace(out))
		if err != nil {
			return nil, err
		}
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (v desktopVault) Seal(binding string, data []byte) ([]byte, error) {
	id := newUUID()
	if id == "" {
		return nil, errors.New("no key id")
	}
	box, err := v.key(id, true)
	if err != nil {
		return nil, err
	}
	return box.Seal([]byte(id), nil, data, []byte(binding)), nil
}

func (v desktopVault) Unseal(binding string, data []byte) ([]byte, error) {
	if len(data) <= 36 {
		return nil, errors.New("invalid credential")
	}
	box, err := v.key(string(data[:36]), false)
	if err != nil {
		return nil, err
	}
	return box.Open(nil, nil, data[36:], []byte(binding))
}
