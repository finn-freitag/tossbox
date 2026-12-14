package artifactstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Local stores payloads as files in a directory (e.g. a mounted volume).
// Layout: <dir>/<first two characters of the name>/<name>; uploads in
// progress live in <dir>/.incoming and are renamed into place on commit.
type Local struct {
	dir string
}

// NewLocal creates the directory backend.
func NewLocal(dir string) (*Local, error) {
	if dir == "" {
		return nil, errors.New("artifact directory not configured")
	}
	if err := os.MkdirAll(filepath.Join(dir, ".incoming"), 0o700); err != nil {
		return nil, fmt.Errorf("artifact directory: %w", err)
	}
	l := &Local{dir: dir}
	// Leftovers of uploads interrupted by a restart.
	if ents, err := os.ReadDir(filepath.Join(dir, ".incoming")); err == nil {
		for _, e := range ents {
			os.Remove(filepath.Join(dir, ".incoming", e.Name()))
		}
	}
	return l, nil
}

// Backend implements Storage.
func (l *Local) Backend() string { return "local" }

func (l *Local) path(key string) (string, error) {
	if err := CheckName(key); err != nil {
		return "", err
	}
	sub := key
	if len(sub) > 2 {
		sub = sub[:2]
	}
	return filepath.Join(l.dir, sub, key), nil
}

// Put implements Storage.
func (l *Local) Put(ctx context.Context, name string, r io.Reader) (string, error) {
	dst, err := l.path(name)
	if err != nil {
		return "", err
	}
	var rnd [8]byte
	rand.Read(rnd[:])
	tmp := filepath.Join(l.dir, ".incoming", name+"."+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if _, err := io.Copy(f, ctxReader{ctx, r}); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	ok = true
	return name, nil
}

// Open implements Storage.
func (l *Local) Open(_ context.Context, key string, offset int64) (io.ReadCloser, error) {
	p, err := l.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if offset > st.Size() {
			f.Close()
			return nil, fmt.Errorf("offset %d beyond the end of the object (%d bytes)", offset, st.Size())
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

// Delete implements Storage.
func (l *Local) Delete(_ context.Context, key string) error {
	p, err := l.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ctxReader stops reading once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
