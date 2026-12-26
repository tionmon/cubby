package vfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config configures an S3-compatible mount (AWS S3 / R2 / MinIO / OSS / COS / B2).
type S3Config struct {
	Endpoint       string
	Region         string
	Bucket         string
	AccessKey      string
	SecretKey      string
	Prefix         string
	UseSSL         bool
	ForcePathStyle bool
	Direct         bool
}

type S3FS struct {
	client *minio.Client
	core   *minio.Core
	bucket string
	prefix string
	direct bool
}

func NewS3(cfg S3Config) (*S3FS, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("s3: bucket is required")
	}
	endpoint := strings.TrimSpace(cfg.Endpoint)
	useSSL := cfg.UseSSL
	if strings.HasPrefix(endpoint, "https://") {
		useSSL = true
		endpoint = strings.TrimPrefix(endpoint, "https://")
	} else if strings.HasPrefix(endpoint, "http://") {
		useSSL = false
		endpoint = strings.TrimPrefix(endpoint, "http://")
	} else if endpoint == "" {
		endpoint = "s3.amazonaws.com"
		useSSL = true
	}
	endpoint = strings.TrimRight(endpoint, "/")

	lookup := minio.BucketLookupAuto
	if cfg.ForcePathStyle {
		lookup = minio.BucketLookupPath
	}

	opts := &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       useSSL,
		Region:       cfg.Region,
		BucketLookup: lookup,
	}
	client, err := minio.New(endpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("minio client: %w", err)
	}
	core, err := minio.NewCore(endpoint, opts)
	if err != nil {
		return nil, fmt.Errorf("minio core: %w", err)
	}
	prefix := strings.Trim(cfg.Prefix, "/")
	return &S3FS{
		client: client,
		core:   core,
		bucket: cfg.Bucket,
		prefix: prefix,
		direct: cfg.Direct,
	}, nil
}

func (s *S3FS) Close() error { return nil }

func (s *S3FS) Caps() Caps {
	return Caps{
		Presign:    s.direct,
		ServerCopy: true,
		Rename:     true,
		Thumbnails: false,
	}
}

func (s *S3FS) objKey(rel string) string {
	if s.prefix == "" {
		return rel
	}
	if rel == "" {
		return s.prefix
	}
	return s.prefix + "/" + rel
}

func (s *S3FS) dirPrefix(rel string) string {
	k := s.objKey(rel)
	if k == "" {
		return ""
	}
	return strings.TrimRight(k, "/") + "/"
}

func (s *S3FS) List(ctx context.Context, dir string, cursor string, limit int) ([]Entry, string, error) {
	rel, err := CleanRel(dir)
	if err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	pfx := s.dirPrefix(rel)
	res, err := s.core.ListObjectsV2(s.bucket, pfx, "", cursor, "/", limit)
	if err != nil {
		return nil, "", err
	}

	seen := map[string]bool{}
	entries := make([]Entry, 0, len(res.CommonPrefixes)+len(res.Contents))
	for _, cp := range res.CommonPrefixes {
		name := strings.TrimSuffix(strings.TrimPrefix(cp.Prefix, pfx), "/")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		entries = append(entries, Entry{
			Name:  name,
			Path:  joinRel(rel, name),
			IsDir: true,
		})
	}
	for _, obj := range res.Contents {
		if obj.Key == pfx {
			continue
		}
		name := strings.TrimPrefix(obj.Key, pfx)
		if name == "" || strings.Contains(name, "/") {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		entries = append(entries, Entry{
			Name:    name,
			Path:    joinRel(rel, name),
			Size:    obj.Size,
			ModTime: obj.LastModified,
			IsDir:   false,
			Mime:    GuessMime(name),
			ETag:    obj.ETag,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	next := ""
	if res.IsTruncated {
		next = res.NextContinuationToken
	}
	return entries, next, nil
}

func (s *S3FS) Stat(ctx context.Context, p string) (Entry, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return Entry{}, err
	}
	if rel == "" {
		return Entry{Name: "/", Path: "", IsDir: true}, nil
	}
	key := s.objKey(rel)
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err == nil {
		ct := info.ContentType
		if ct == "" {
			ct = GuessMime(rel)
		}
		return Entry{
			Name:    path.Base(rel),
			Path:    rel,
			Size:    info.Size,
			ModTime: info.LastModified,
			IsDir:   false,
			Mime:    ct,
			ETag:    info.ETag,
		}, nil
	}
	// Check if virtual directory exists
	pfx := s.dirPrefix(rel)
	res, lerr := s.core.ListObjectsV2(s.bucket, pfx, "", "", "/", 1)
	if lerr == nil && (len(res.Contents) > 0 || len(res.CommonPrefixes) > 0) {
		return Entry{Name: path.Base(rel), Path: rel, IsDir: true}, nil
	}
	return Entry{}, ErrNotFound
}

type s3SeekReader struct {
	ctx    context.Context
	client *minio.Client
	bucket string
	key    string
	size   int64
	offset int64
	body   io.ReadCloser
}

func (r *s3SeekReader) ensureOpen() error {
	if r.body != nil {
		return nil
	}
	if r.offset >= r.size {
		return io.EOF
	}
	opts := minio.GetObjectOptions{}
	if r.offset > 0 {
		if err := opts.SetRange(r.offset, r.size-1); err != nil {
			return err
		}
	}
	obj, err := r.client.GetObject(r.ctx, r.bucket, r.key, opts)
	if err != nil {
		return err
	}
	r.body = obj
	return nil
}

func (r *s3SeekReader) Read(p []byte) (int, error) {
	if r.offset >= r.size {
		return 0, io.EOF
	}
	if err := r.ensureOpen(); err != nil {
		return 0, err
	}
	n, err := r.body.Read(p)
	r.offset += int64(n)
	return n, err
}

func (r *s3SeekReader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.offset + offset
	case io.SeekEnd:
		next = r.size + offset
	default:
		return 0, errors.New("s3: invalid seek whence")
	}
	if next < 0 {
		return 0, errors.New("s3: negative seek offset")
	}
	if next != r.offset && r.body != nil {
		_ = r.body.Close()
		r.body = nil
	}
	r.offset = next
	return r.offset, nil
}

func (r *s3SeekReader) Close() error {
	if r.body != nil {
		err := r.body.Close()
		r.body = nil
		return err
	}
	return nil
}

func (s *S3FS) Open(ctx context.Context, p string) (ReadSeekCloser, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, ErrIsDir
	}
	key := s.objKey(rel)
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return nil, ErrNotFound
	}
	return &s3SeekReader{
		ctx:    ctx,
		client: s.client,
		bucket: s.bucket,
		key:    key,
		size:   info.Size,
	}, nil
}

type pipeWriteCloser struct {
	pw   *io.PipeWriter
	done <-chan error
}

func (p *pipeWriteCloser) Write(b []byte) (int, error) { return p.pw.Write(b) }
func (p *pipeWriteCloser) Close() error {
	cerr := p.pw.Close()
	perr := <-p.done
	if perr != nil {
		return perr
	}
	return cerr
}

func (s *S3FS) Create(ctx context.Context, p string, size int64) (io.WriteCloser, error) {
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	if rel == "" {
		return nil, ErrInvalidPath
	}
	key := s.objKey(rel)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, putErr := s.client.PutObject(ctx, s.bucket, key, pr, size, minio.PutObjectOptions{
			ContentType: GuessMime(rel),
		})
		_ = pr.CloseWithError(putErr)
		done <- putErr
	}()
	return &pipeWriteCloser{pw: pw, done: done}, nil
}

func (s *S3FS) Mkdir(ctx context.Context, p string) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	key := s.dirPrefix(rel)
	_, err = s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(nil), 0, minio.PutObjectOptions{})
	return err
}

func (s *S3FS) Remove(ctx context.Context, p string, recursive bool) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	if rel == "" {
		return ErrInvalidPath
	}
	key := s.objKey(rel)
	if !recursive {
		return s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	}
	// Remove exact object + any prefix children
	_ = s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	delCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	pfx := s.dirPrefix(rel)
	objsCh := make(chan minio.ObjectInfo)
	go func() {
		defer close(objsCh)
		for obj := range s.client.ListObjects(delCtx, s.bucket, minio.ListObjectsOptions{Prefix: pfx, Recursive: true}) {
			if obj.Err != nil {
				continue
			}
			select {
			case objsCh <- obj:
			case <-delCtx.Done():
				return
			}
		}
	}()
	for rerr := range s.client.RemoveObjects(delCtx, s.bucket, objsCh, minio.RemoveObjectsOptions{}) {
		if rerr.Err != nil {
			cancel()
			return rerr.Err
		}
	}
	return nil
}

func (s *S3FS) Copy(ctx context.Context, from, to string) error {
	src, err := CleanRel(from)
	if err != nil {
		return err
	}
	dst, err := CleanRel(to)
	if err != nil {
		return err
	}
	if src == "" || dst == "" {
		return ErrInvalidPath
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return fmt.Errorf("%w: cannot copy path into itself", ErrInvalidPath)
	}
	st, err := s.Stat(ctx, src)
	if err != nil {
		return err
	}
	if !st.IsDir {
		_, err = s.client.CopyObject(ctx,
			minio.CopyDestOptions{Bucket: s.bucket, Object: s.objKey(dst)},
			minio.CopySrcOptions{Bucket: s.bucket, Object: s.objKey(src)},
		)
		return err
	}
	srcPfx := s.dirPrefix(src)
	dstPfx := s.dirPrefix(dst)
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: srcPfx, Recursive: true}) {
		if obj.Err != nil {
			return obj.Err
		}
		suffix := strings.TrimPrefix(obj.Key, srcPfx)
		_, err := s.client.CopyObject(ctx,
			minio.CopyDestOptions{Bucket: s.bucket, Object: dstPfx + suffix},
			minio.CopySrcOptions{Bucket: s.bucket, Object: obj.Key},
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *S3FS) Rename(ctx context.Context, from, to string) error {
	src, err := CleanRel(from)
	if err != nil {
		return err
	}
	dst, err := CleanRel(to)
	if err != nil {
		return err
	}
	if src == "" || dst == "" {
		return ErrInvalidPath
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return fmt.Errorf("%w: cannot rename path into itself", ErrInvalidPath)
	}
	if err := s.Copy(ctx, src, dst); err != nil {
		return err
	}
	return s.Remove(ctx, src, true)
}

// PresignGet issues a presigned GET URL forcing attachment download.
func (s *S3FS) PresignGet(ctx context.Context, p string, ttl time.Duration, filename string) (string, error) {
	if !s.direct {
		return "", ErrUnsupported
	}
	rel, err := CleanRel(p)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	if filename == "" {
		filename = path.Base(rel)
	}
	reqParams := make(url.Values)
	reqParams.Set("response-content-disposition", fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(filename, `"`, `_`)))
	u, err := s.client.PresignedGetObject(ctx, s.bucket, s.objKey(rel), ttl, reqParams)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// PresignMultipart creates an S3 multipart upload and presigns PUT URLs for each part.
func (s *S3FS) PresignMultipart(ctx context.Context, p string, size int64) (*MultipartPlan, error) {
	if !s.direct {
		return nil, ErrUnsupported
	}
	rel, err := CleanRel(p)
	if err != nil {
		return nil, err
	}
	key := s.objKey(rel)
	const partSize int64 = 16 * 1024 * 1024 // 16 MiB parts
	partCount := int((size + partSize - 1) / partSize)
	if partCount < 1 {
		partCount = 1
	}
	if partCount > 10000 {
		return nil, errors.New("s3: file too large for multipart upload")
	}

	uploadID, err := s.core.NewMultipartUpload(ctx, s.bucket, key, minio.PutObjectOptions{
		ContentType: GuessMime(rel),
	})
	if err != nil {
		return nil, err
	}

	parts := make([]PresignedPart, 0, partCount)
	for i := 1; i <= partCount; i++ {
		q := make(url.Values)
		q.Set("partNumber", strconv.Itoa(i))
		q.Set("uploadId", uploadID)
		u, err := s.client.Presign(ctx, http.MethodPut, s.bucket, key, time.Hour, q)
		if err != nil {
			_ = s.core.AbortMultipartUpload(ctx, s.bucket, key, uploadID)
			return nil, err
		}
		parts = append(parts, PresignedPart{PartNumber: i, URL: u.String()})
	}
	return &MultipartPlan{
		UploadID: uploadID,
		Key:      rel,
		PartSize: partSize,
		Parts:    parts,
	}, nil
}

func (s *S3FS) CompleteMultipart(ctx context.Context, p, uploadID string, parts []CompletedPart) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	mp := make([]minio.CompletePart, len(parts))
	for i, pt := range parts {
		mp[i] = minio.CompletePart{PartNumber: pt.PartNumber, ETag: pt.ETag}
	}
	_, err = s.core.CompleteMultipartUpload(ctx, s.bucket, s.objKey(rel), uploadID, mp, minio.PutObjectOptions{})
	return err
}

func (s *S3FS) AbortMultipart(ctx context.Context, p, uploadID string) error {
	rel, err := CleanRel(p)
	if err != nil {
		return err
	}
	return s.core.AbortMultipartUpload(ctx, s.bucket, s.objKey(rel), uploadID)
}

func (s *S3FS) CheckCORS(ctx context.Context) (bool, string) {
	corsCfg, err := s.client.GetBucketCors(ctx, s.bucket)
	if err != nil {
		return false, fmt.Sprintf("未能读取桶 CORS 配置（%v）。如浏览器直传失败将自动回退服务端流式代理。", err)
	}
	if corsCfg == nil || len(corsCfg.CORSRules) == 0 {
		return false, "桶未配置 CORS 规则，浏览器预签名直传可能会被拦截（将自动回退代理）。"
	}
	b, _ := json.Marshal(corsCfg.CORSRules)
	return true, fmt.Sprintf("已检测到 %d 条 CORS 规则：%s", len(corsCfg.CORSRules), string(b))
}
