// Package blob stores files (profile pictures) in S3-compatible object storage:
// MinIO locally, S3 or GCS (through its S3 interface) in the cloud.
package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// Store saves, reads and removes objects by key.
type Store interface {
	Put(ctx context.Context, key string, data []byte, contentType string) error
	// Get reads an object back; ErrNotFound when there is none under the key.
	Get(ctx context.Context, key string) (*Object, error)
	Delete(ctx context.Context, key string) error
}

// Object is a stored file.
type Object struct {
	Data        []byte
	ContentType string
}

// ErrNotFound means there is no object under the key.
var ErrNotFound = errors.New("blob: no such object")

// maxObjectBytes bounds what Get reads into memory. Profile pictures are far smaller.
const maxObjectBytes = 8 << 20

// PublicPrefix is the key prefix whose objects are readable by anyone with the URL.
const PublicPrefix = "avatars/"

// S3 is a Store backed by an S3-compatible service.
type S3 struct {
	client *minio.Client
	bucket string
}

// NewS3 connects to the configured object storage. With S3_AUTO_CREATE_BUCKET (local
// only) it also creates the bucket and makes the avatar prefix publicly readable; a
// failure there is logged, not fatal, because storage is not needed to start serving.
func NewS3(ctx context.Context, cfg *config.Config, log *slog.Logger) (*S3, error) {
	client, err := minio.New(cfg.S3Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.S3AccessKeyID, cfg.S3SecretAccessKey, ""),
		Secure: cfg.S3UseSSL,
		Region: cfg.S3Region,
	})
	if err != nil {
		return nil, fmt.Errorf("object storage: %w", err)
	}
	s := &S3{client: client, bucket: cfg.S3Bucket}
	if cfg.S3AutoCreateBucket {
		if err := s.ensureBucket(ctx, cfg.S3Region); err != nil {
			log.Warn("could not prepare the storage bucket; uploads will fail until it exists", "bucket", cfg.S3Bucket, "err", err)
		}
	}
	return s, nil
}

func (s *S3) ensureBucket(ctx context.Context, region string) error {
	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !exists {
		if err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{Region: region}); err != nil {
			return err
		}
	}
	policy := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["*"]},`+
		`"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::%s/%s*"]}]}`, s.bucket, PublicPrefix)
	return s.client.SetBucketPolicy(ctx, s.bucket, policy)
}

// Put implements Store. Keys are unique per upload, so objects can be cached forever.
func (s *S3) Put(ctx context.Context, key string, data []byte, contentType string) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{
		ContentType:  contentType,
		CacheControl: "public, max-age=31536000, immutable",
	})
	return err
}

// Get implements Store.
func (s *S3) Get(ctx context.Context, key string) (*Object, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	info, err := obj.Stat()
	if err != nil {
		if code := minio.ToErrorResponse(err).Code; code == "NoSuchKey" || code == "NotFound" {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if info.Size > maxObjectBytes {
		return nil, fmt.Errorf("object %s is too large to read (%d bytes)", key, info.Size)
	}
	data, err := io.ReadAll(io.LimitReader(obj, maxObjectBytes))
	if err != nil {
		return nil, err
	}
	return &Object{Data: data, ContentType: info.ContentType}, nil
}

// Delete implements Store. Deleting a missing object is not an error.
func (s *S3) Delete(ctx context.Context, key string) error {
	return s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}

// Memory is an in-process Store for tests.
type Memory struct {
	mu      sync.Mutex
	Objects map[string][]byte
	types   map[string]string
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory { return &Memory{Objects: map[string][]byte{}, types: map[string]string{}} }

// Put implements Store.
func (m *Memory) Put(_ context.Context, key string, data []byte, contentType string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Objects[key] = append([]byte(nil), data...)
	m.types[key] = contentType
	return nil
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, key string) (*Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.Objects[key]
	if !ok {
		return nil, ErrNotFound
	}
	return &Object{Data: append([]byte(nil), data...), ContentType: m.types[key]}, nil
}

// Delete implements Store.
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.Objects, key)
	return nil
}

// Bytes returns what is stored under a key, for tests.
func (m *Memory) Bytes(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.Objects[key]
	return data, ok
}

// Len returns the number of stored objects.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.Objects)
}
