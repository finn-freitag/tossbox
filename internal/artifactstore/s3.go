package artifactstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// DefaultS3PartSize is the multipart chunk size. Payload sizes are unknown
// in advance (streamed uploads), so this also bounds the object size to
// 10 000 parts (640 GiB at 64 MiB) and is buffered in memory per upload.
const DefaultS3PartSize = 64 << 20

// S3 stores payloads in an S3-compatible bucket (AWS, MinIO, Garage,
// SeaweedFS, Ceph RGW, ...). Objects are named <prefix><artifact id>.
type S3 struct {
	c        *minio.Client
	bucket   string
	prefix   string
	partSize uint64
}

// NewS3 creates the S3 backend and checks that the bucket exists.
func NewS3(ctx context.Context, c Config) (*S3, error) {
	if c.S3Endpoint == "" || c.S3Bucket == "" {
		return nil, errors.New("S3 artifact storage needs an endpoint and a bucket")
	}
	endpoint, secure := c.S3Endpoint, !c.S3Insecure
	if strings.Contains(endpoint, "://") {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("invalid S3 endpoint %q", c.S3Endpoint)
		}
		endpoint, secure = u.Host, u.Scheme == "https"
	}
	lookup := minio.BucketLookupAuto
	switch c.S3PathStyle {
	case "true":
		lookup = minio.BucketLookupPath
	case "false":
		lookup = minio.BucketLookupDNS
	case "", "auto":
	default:
		return nil, fmt.Errorf("S3 path style must be auto, true or false, got %q", c.S3PathStyle)
	}
	cl, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(c.S3AccessKey, c.S3SecretKey, ""),
		Secure:       secure,
		Region:       c.S3Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}
	ok, err := cl.BucketExists(ctx, c.S3Bucket)
	if err != nil {
		return nil, fmt.Errorf("S3 bucket %s: %w", c.S3Bucket, err)
	}
	if !ok {
		return nil, fmt.Errorf("S3 bucket %s does not exist", c.S3Bucket)
	}
	ps := c.S3PartSize
	if ps <= 0 {
		ps = DefaultS3PartSize
	}
	if ps < 5<<20 {
		return nil, errors.New("S3 part size must be at least 5 MiB")
	}
	return &S3{c: cl, bucket: c.S3Bucket, prefix: c.S3Prefix, partSize: uint64(ps)}, nil
}

// Backend implements Storage.
func (s *S3) Backend() string { return "s3" }

func (s *S3) object(key string) (string, error) {
	if err := CheckName(key); err != nil {
		return "", err
	}
	return s.prefix + key, nil
}

// Put implements Storage. With an unknown size minio-go uploads in parts
// and only completes the multipart upload after the reader hit EOF; on a
// reader error it aborts the upload, so nothing becomes visible.
func (s *S3) Put(ctx context.Context, name string, r io.Reader) (string, error) {
	obj, err := s.object(name)
	if err != nil {
		return "", err
	}
	_, err = s.c.PutObject(ctx, s.bucket, obj, ctxReader{ctx, r}, -1, minio.PutObjectOptions{
		ContentType: "application/octet-stream",
		PartSize:    s.partSize,
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

// Open implements Storage.
func (s *S3) Open(ctx context.Context, key string, offset int64) (io.ReadCloser, error) {
	obj, err := s.object(key)
	if err != nil {
		return nil, err
	}
	st, err := s.c.StatObject(ctx, s.bucket, obj, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" || minio.ToErrorResponse(err).StatusCode == 404 {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if offset > st.Size {
		return nil, fmt.Errorf("offset %d beyond the end of the object (%d bytes)", offset, st.Size)
	}
	if offset == st.Size {
		return io.NopCloser(strings.NewReader("")), nil
	}
	opts := minio.GetObjectOptions{}
	if offset > 0 {
		if err := opts.SetRange(offset, 0); err != nil {
			return nil, err
		}
	}
	return s.c.GetObject(ctx, s.bucket, obj, opts)
}

// Delete implements Storage.
func (s *S3) Delete(ctx context.Context, key string) error {
	obj, err := s.object(key)
	if err != nil {
		return err
	}
	return s.c.RemoveObject(ctx, s.bucket, obj, minio.RemoveObjectOptions{})
}
