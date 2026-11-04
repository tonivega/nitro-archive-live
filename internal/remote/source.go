package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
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

func Open(ctx context.Context, name string) (Source, error) {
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
		bucket, key := u.Host, strings.TrimPrefix(u.Path, "/")
		if bucket == "" || key == "" { return nil, errors.New("S3 URL must be s3://bucket/key") }
		region := os.Getenv("AWS_REGION")
		if region == "" { region = "us-east-1" }
		cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
		if err != nil { return nil, err }
		client := s3.NewFromConfig(cfg, func(o *s3.Options) {
			if endpoint := os.Getenv("NITROARCHIVE_S3_ENDPOINT"); endpoint != "" { o.BaseEndpoint = aws.String(endpoint) }
			o.UsePathStyle = envBool("NITROARCHIVE_S3_PATH_STYLE")
		})
		head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &key})
		if err != nil { return nil, err }
		if head.ContentLength == nil { return nil, errors.New("S3 object has no content length") }
		return &s3Source{client: client, bucket: bucket, key: key, size: *head.ContentLength}, nil
	}
	f, err := os.Open(name)
	if err != nil { return nil, err }
	st, err := f.Stat()
	if err != nil { f.Close(); return nil, err }
	return &fileSource{File: f, size: st.Size()}, nil
}

func envBool(name string) bool {
	v, _ := strconv.ParseBool(os.Getenv(name))
	return v
}
