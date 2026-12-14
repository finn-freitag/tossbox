package artifactstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// failingReader returns data and then an error instead of EOF.
type failingReader struct {
	r   io.Reader
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, f.err
	}
	return n, err
}

// conformance runs the behaviour every backend must have.
func conformance(t *testing.T, s Storage, size int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	data := make([]byte, size)
	rand.Read(data)
	name := "0b0c6a1e-5a2e-4b1f-9f43-" + strings.Repeat("a", 12)

	if _, err := s.Put(ctx, "../evil", bytes.NewReader(data)); err == nil {
		t.Fatal("invalid name accepted")
	}

	// A failing reader must not leave an object behind.
	failName := "f0000000-0000-0000-0000-000000000001"
	if _, err := s.Put(ctx, failName, &failingReader{bytes.NewReader(data[:size/2]), errors.New("sha256 mismatch")}); err == nil {
		t.Fatal("put with a failing reader succeeded")
	}

	key, err := s.Put(ctx, name, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	for _, off := range []int64{0, 1, int64(size / 3), int64(size)} {
		rc, err := s.Open(ctx, key, off)
		if err != nil {
			t.Fatalf("open at %d: %v", off, err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read at %d: %v", off, err)
		}
		if !bytes.Equal(got, data[off:]) {
			t.Fatalf("read at %d: %d bytes, want %d", off, len(got), size-int(off))
		}
	}
	if _, err := s.Open(ctx, key, int64(size)+1); err == nil {
		t.Fatal("open beyond the end succeeded")
	}
	// Closing early must not hang or fail.
	rc, err := s.Open(ctx, key, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	io.ReadFull(rc, buf)
	if err := rc.Close(); err != nil {
		t.Fatalf("early close: %v", err)
	}

	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Open(ctx, key, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open after delete: %v", err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

func TestLocal(t *testing.T) {
	dir := t.TempDir()
	s, err := NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, s, 3<<20+17)
	ents, _ := os.ReadDir(dir + "/.incoming")
	if len(ents) != 0 {
		t.Fatalf("leftovers in .incoming: %v", ents)
	}
	// Cancelled context: nothing stored.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Put(ctx, "c0000000-0000-0000-0000-000000000001", bytes.NewReader([]byte("x"))); err == nil {
		t.Fatal("put with a cancelled context succeeded")
	}
	if _, err := s.Open(context.Background(), "c0000000-0000-0000-0000-000000000001", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancelled put left an object: %v", err)
	}
}

// TestS3 runs against a real S3-compatible server (e.g. MinIO):
//
//	TOSSBOX_TEST_S3_ENDPOINT=http://127.0.0.1:9000 TOSSBOX_TEST_S3_ACCESS_KEY=... TOSSBOX_TEST_S3_SECRET_KEY=... TOSSBOX_TEST_S3_BUCKET=test
func TestS3(t *testing.T) {
	ep := os.Getenv("TOSSBOX_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("TOSSBOX_TEST_S3_ENDPOINT not set")
	}
	s, err := NewS3(context.Background(), Config{
		S3Endpoint: ep, S3Bucket: os.Getenv("TOSSBOX_TEST_S3_BUCKET"), S3Prefix: "tossbox-test/",
		S3AccessKey: os.Getenv("TOSSBOX_TEST_S3_ACCESS_KEY"), S3SecretKey: os.Getenv("TOSSBOX_TEST_S3_SECRET_KEY"),
		S3Region: os.Getenv("TOSSBOX_TEST_S3_REGION"), S3PathStyle: "true", S3PartSize: 5 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Larger than one part: exercises the multipart path and its abort.
	conformance(t, s, 11<<20+5)
	if _, err := s.Open(context.Background(), "f0000000-0000-0000-0000-000000000001", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed multipart upload left an object: %v", err)
	}
}

func TestResticForReal(t *testing.T) {
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic not installed")
	}
	repo := t.TempDir() + "/repo"
	s, err := NewRestic(context.Background(), Config{ResticRepository: repo, ResticPassword: "test-password"})
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, s, 2<<20+3)
	// The failed put must not have produced a snapshot.
	out, err := s.run(context.Background(), nil, "snapshots", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "f0000000") {
		t.Fatalf("interrupted backup left a snapshot: %s", out)
	}
	// Re-opening an existing repository works.
	if _, err := NewRestic(context.Background(), Config{ResticRepository: repo, ResticPassword: "test-password"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRestic(context.Background(), Config{ResticRepository: repo, ResticPassword: "wrong"}); err == nil {
		t.Fatal("wrong password accepted")
	}
	if _, _, err := parseKey("abc:../x"); err == nil {
		t.Fatal("bad key accepted")
	}
}
