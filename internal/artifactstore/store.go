// Package artifactstore keeps artifact payloads (exported backups, captured
// images) for the dashboard. Backends: a local directory, any S3-compatible
// object store, or a restic repository. Agents never see where payloads
// live; they only talk to the dashboard's Artifacts gRPC service.
//
// All backends commit atomically: Put only makes an object visible when its
// reader returned io.EOF. If the reader fails (e.g. the uploader's sha256
// didn't match) or the context ends, nothing is stored.
package artifactstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// ErrNotFound is returned by Open for keys that don't exist.
var ErrNotFound = errors.New("artifact payload not found")

// Storage is an artifact payload backend.
type Storage interface {
	// Backend is the backend's name ("local", "s3", "restic").
	Backend() string
	// Put stores the stream as a new object for the artifact named name and
	// returns its storage key. The object exists only if r ended with
	// io.EOF and Put returned nil.
	Put(ctx context.Context, name string, r io.Reader) (key string, err error)
	// Open reads an object starting at offset (0 <= offset <= size).
	Open(ctx context.Context, key string, offset int64) (io.ReadCloser, error)
	// Delete removes an object. Deleting a missing object is not an error.
	Delete(ctx context.Context, key string) error
}

// validName matches artifact ids (the protocol allows [A-Za-z0-9-], <= 64).
var validName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// CheckName validates an artifact name used as (part of) a storage key.
func CheckName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid artifact name %q", name)
	}
	return nil
}

// Config selects and configures a backend.
type Config struct {
	Backend string // local (default), s3, restic

	// local
	Dir string

	// s3
	S3Endpoint  string // host[:port] or http(s)://host[:port]
	S3Region    string
	S3Bucket    string
	S3Prefix    string
	S3AccessKey string
	S3SecretKey string
	// S3PathStyle: "auto" (default), "true" (path-style URLs, e.g. MinIO) or "false" (virtual-hosted).
	S3PathStyle string
	S3Insecure  bool // plain HTTP when the endpoint has no scheme
	S3PartSize  int64

	// restic
	ResticBinary     string
	ResticRepository string
	ResticPassword   string
	// ResticEnv are extra environment variables for restic (e.g. backend
	// credentials); the dashboard's own environment is inherited as well.
	ResticEnv []string
}

// New creates the configured backend.
func New(ctx context.Context, c Config) (Storage, error) {
	switch c.Backend {
	case "", "local":
		return NewLocal(c.Dir)
	case "s3":
		return NewS3(ctx, c)
	case "restic":
		return NewRestic(ctx, c)
	default:
		return nil, fmt.Errorf("unknown artifact storage backend %q (local, s3 or restic)", c.Backend)
	}
}

// skipReader discards the first n bytes of r (for backends without ranged reads).
func skip(r io.Reader, n int64) error {
	if n <= 0 {
		return nil
	}
	got, err := io.CopyN(io.Discard, r, n)
	if err == io.EOF && got < n {
		return fmt.Errorf("offset %d beyond the end of the object (%d bytes)", n, got)
	}
	return err
}
