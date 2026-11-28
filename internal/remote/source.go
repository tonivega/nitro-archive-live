// Copyright (c) 2026 Antonio Vega Alvarez
// Licensed under the Apache License, Version 2.0.
// https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"archive-remote.nitrobutton.com/nitro-archive-live/internal/blockdev"
	appconfig "archive-remote.nitrobutton.com/nitro-archive-live/internal/config"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type Source interface {
	io.ReaderAt
	Size() int64
	Close() error
}

type fileSource struct { *os.File; size int64 }
func (f *fileSource) Size() int64 { return f.size }

type httpSource struct { client *http.Client; url string; size int64 }
func (h *httpSource) Size() int64 { return h.size }
func (h *httpSource) Close() error { return nil }
func (h *httpSource) ReadAt(p []byte, off int64) (int, error) {
	if off >= h.size { return 0, io.EOF }
	req, err := http.NewRequest(http.MethodGet, h.url, nil)
	if err != nil { return 0, err }
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+int64(len(p))-1))
	resp, err := h.client.Do(req)
	if err != nil { return 0, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && !(off == 0 && resp.StatusCode == http.StatusOK) {
		return 0, fmt.Errorf("range GET returned %s", resp.Status)
	}
	n, err := io.ReadFull(resp.Body, p)
	if err == io.ErrUnexpectedEOF && off+int64(n) == h.size { err = io.EOF }
	return n, err
}

type s3Source struct { client *s3.Client; bucket, key string; size int64 }
func (s *s3Source) Size() int64 { return s.size }
func (s *s3Source) Close() error { return nil }
func (s *s3Source) ReadAt(p []byte, off int64) (int, error) {
	if off >= s.size { return 0, io.EOF }
	end := off+int64(len(p))-1
	out, err := s.client.GetObject(context.Background(), &s3.GetObjectInput{Bucket: &s.bucket, Key: &s.key, Range: aws.String(fmt.Sprintf("bytes=%d-%d", off, end))})
	if err != nil { return 0, err }
	defer out.Body.Close()
	n, err := io.ReadFull(out.Body, p)
	if err == io.ErrUnexpectedEOF && off+int64(n) == s.size { err = io.EOF }
	return n, err
}

type s3Sink struct {
	ctx       context.Context
	client    *s3.Client
	bucket    string
	key       string
	uploadID  string
	partSize  int
	buffer    []byte
	parts     []types.CompletedPart
	once      sync.Once
	err       error
}

func (s *s3Sink) Write(p []byte) (int, error) {
	if s.err != nil { return 0, s.err }
	written := 0
	for len(p) > 0 {
		space := s.partSize - len(s.buffer)
		n := len(p)
		if n > space { n = space }
		s.buffer = append(s.buffer, p[:n]...)
		p, written = p[n:], written+n
		if len(s.buffer) == s.partSize {
			if err := s.uploadPart(); err != nil { s.err = err; return written, err }
		}
	}
	return written, nil
}

func (s *s3Sink) uploadPart() error {
	if len(s.parts) >= 10000 { return errors.New("S3 multipart upload would exceed 10,000 parts") }
	partNumber := int32(len(s.parts) + 1)
	out, err := s.client.UploadPart(s.ctx, &s3.UploadPartInput{Bucket: &s.bucket, Key: &s.key, UploadId: &s.uploadID, PartNumber: &partNumber, Body: bytes.NewReader(s.buffer)})
	if err != nil { return err }
	s.parts = append(s.parts, types.CompletedPart{ETag: out.ETag, PartNumber: &partNumber})
	s.buffer = s.buffer[:0]
	return nil
}

func (s *s3Sink) Close() error {
	s.once.Do(func() {
		if s.err == nil && len(s.buffer) > 0 { s.err = s.uploadPart() }
		if s.err == nil && len(s.parts) == 0 {
			_, s.err = s.client.PutObject(s.ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &s.key, Body: bytes.NewReader(nil)})
			_, _ = s.client.AbortMultipartUpload(s.ctx, &s3.AbortMultipartUploadInput{Bucket: &s.bucket, Key: &s.key, UploadId: &s.uploadID})
			return
		}
		if s.err == nil {
			_, s.err = s.client.CompleteMultipartUpload(s.ctx, &s3.CompleteMultipartUploadInput{Bucket: &s.bucket, Key: &s.key, UploadId: &s.uploadID, MultipartUpload: &types.CompletedMultipartUpload{Parts: s.parts}})
		}
		if s.err != nil {
			_, _ = s.client.AbortMultipartUpload(s.ctx, &s3.AbortMultipartUploadInput{Bucket: &s.bucket, Key: &s.key, UploadId: &s.uploadID})
		}
	})
	return s.err
}

func parseS3URL(name string) (string, string, error) {
	u, err := url.Parse(name)
	if err != nil || u.Scheme != "s3" {
		return "", "", errors.New("invalid S3 URL")
	}
	bucket, key := u.Host, strings.TrimPrefix(u.Path, "/")
	if bucket == "" || key == "" {
		return "", "", errors.New("S3 URL must be s3://bucket/key")
	}
	return bucket, key, nil
}

func newS3Client(ctx context.Context, defaults appconfig.Config) (*s3.Client, error) {
	region := os.Getenv("AWS_REGION")
	if region == "" { region = defaults.AWSRegion }
	if region == "" { region = "us-east-1" }
	loadOptions := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(region)}
	if os.Getenv("AWS_ACCESS_KEY_ID") == "" && os.Getenv("AWS_SECRET_ACCESS_KEY") == "" && defaults.AWSAccessKeyID != "" && defaults.AWSSecretAccessKey != "" {
		provider := credentials.NewStaticCredentialsProvider(defaults.AWSAccessKeyID, defaults.AWSSecretAccessKey, defaults.AWSSessionToken)
		loadOptions = append(loadOptions, awsconfig.WithCredentialsProvider(provider))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, loadOptions...)
	if err != nil { return nil, err }
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		endpoint := os.Getenv("NITROARCHIVE_S3_ENDPOINT")
		if endpoint == "" { endpoint = defaults.S3Endpoint }
		if endpoint != "" { o.BaseEndpoint = aws.String(endpoint) }
		if _, present := os.LookupEnv("NITROARCHIVE_S3_PATH_STYLE"); present {
			o.UsePathStyle = envBool("NITROARCHIVE_S3_PATH_STYLE")
		} else {
			o.UsePathStyle = defaults.S3PathStyle
		}
	}), nil
}

// Warnings receives non-fatal diagnostics such as the multipart part-size warning.
var Warnings io.Writer = os.Stderr

const (
	// MinimumPartSize is the smallest part size allowed by S3 for all but the last part.
	MinimumPartSize = int64(5 << 20)
	// MaximumPartSize is the largest part size allowed by S3.
	MaximumPartSize = int64(5 << 30)
	// DefaultUnknownPartSize is used when the final object size cannot be determined.
	DefaultUnknownPartSize = int64(1 << 30)

	maxParts    = int64(10000)
	targetParts = int64(9000)
)

// CreateWithConfig streams a new object to an S3 URL using a multipart upload.
func CreateWithConfig(ctx context.Context, name string, defaults appconfig.Config) (io.WriteCloser, error) {
	return CreateWithConfigSized(ctx, name, defaults, 0, 0)
}

// CreateWithConfigSized streams a new object to an S3 URL using a multipart upload.
// expectedSize is the best estimate of the final object size, and requestedPartSize
// overrides the automatic choice when it is greater than zero.
func CreateWithConfigSized(ctx context.Context, name string, defaults appconfig.Config, expectedSize, requestedPartSize int64) (io.WriteCloser, error) {
	bucket, key, err := parseS3URL(name)
	if err != nil { return nil, err }
	client, err := newS3Client(ctx, defaults)
	if err != nil { return nil, err }
	partSize, determined := choosePartSize(expectedSize, requestedPartSize)
	if !determined {
		fmt.Fprintf(Warnings, "nitro-archive-live: warning: the S3 multipart part size could not be determined because the final object size is unknown; defaulting to %s per part (maximum object size %s). Use -s3-part-size to set it explicitly, or -input-size to declare the input size.\n",
			formatSize(partSize), formatSize(partSize*maxParts))
	}
	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &bucket, Key: &key})
	if err != nil { return nil, err }
	if created.UploadId == nil { return nil, errors.New("S3 did not return a multipart upload ID") }
	return &s3Sink{ctx: ctx, client: client, bucket: bucket, key: key, uploadID: *created.UploadId, partSize: int(partSize), buffer: make([]byte, 0, partSize)}, nil
}

// choosePartSize returns the multipart part size and whether it could be
// determined from the requested value or the expected object size.
func choosePartSize(expectedSize, requested int64) (int64, bool) {
	if requested > 0 {
		return clampPartSize(requested), true
	}
	if expectedSize <= 0 {
		return DefaultUnknownPartSize, false
	}
	const mib = int64(1 << 20)
	part := (expectedSize + targetParts - 1) / targetParts
	part = ((part + mib - 1) / mib) * mib
	return clampPartSize(part), true
}

func clampPartSize(part int64) int64 {
	if part < MinimumPartSize { return MinimumPartSize }
	if part > MaximumPartSize { return MaximumPartSize }
	return part
}

func formatSize(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n/(1<<30))
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(n)/float64(int64(1)<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n/(1<<20))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

func Open(ctx context.Context, name string) (Source, error) {
	return OpenWithConfig(ctx, name, appconfig.Defaults())
}

func OpenWithConfig(ctx context.Context, name string, defaults appconfig.Config) (Source, error) {
	u, err := url.Parse(name)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		client := &http.Client{}
		req, _ := http.NewRequestWithContext(ctx, http.MethodHead, name, nil)
		resp, err := client.Do(req)
		if err != nil { return nil, err }
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 { return nil, fmt.Errorf("HEAD returned %s", resp.Status) }
		size, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
		if err != nil || size < 0 { return nil, errors.New("HTTP source has no valid Content-Length") }
		return &httpSource{client: client, url: name, size: size}, nil
	}
	if err == nil && u.Scheme == "s3" {
		bucket, key, err := parseS3URL(name)
		if err != nil { return nil, err }
		client, err := newS3Client(ctx, defaults)
		if err != nil { return nil, err }
		head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &key})
		if err != nil { return nil, err }
		if head.ContentLength == nil { return nil, errors.New("S3 object has no content length") }
		return &s3Source{client: client, bucket: bucket, key: key, size: *head.ContentLength}, nil
	}
	f, err := os.Open(name)
	if err != nil { return nil, err }
	st, err := f.Stat()
	if err != nil { f.Close(); return nil, err }
	size := st.Size()
	if blockdev.IsBlockDevice(st.Mode()) {
		n, err := blockdev.Size(f)
		if err != nil { f.Close(); return nil, fmt.Errorf("determine block device size: %w", err) }
		size = n
	}
	return &fileSource{File: f, size: size}, nil
}

func envBool(name string) bool {
	v, _ := strconv.ParseBool(os.Getenv(name))
	return v
}
