package fetchurl

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/proxy"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	// DefaultMaxBytes is the default per-fetch download size cap (512 MiB).
	DefaultMaxBytes int64 = 512 << 20
	// MaxRedirects is the maximum number of HTTP redirects followed per fetch.
	MaxRedirects = 5
	// FetchTimeout bounds the total lifetime of a background fetch task/run.
	FetchTimeout = 10 * time.Minute

	maxStoredTasks         = 50
	maxStoredRuns          = 200
	defaultIntervalSec     = 3600
	minIntervalSec         = 60
	defaultMaxRetries      = 3
	maxAllowedRetries      = 10
	defaultRetryDelaySec   = 10
	minRetryDelaySec       = 1
	maxRetryDelaySec       = 300
	defaultSchedulerTick   = 15 * time.Second
	maxConcurrentScheduled = 4

	StatusPending = "pending"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusError   = "error"

	RunStatusRunning   = "running"
	RunStatusSuccess   = "success"
	RunStatusUnchanged = "unchanged"
	RunStatusError     = "error"

	ModeOnce      = "once"
	ModeRecurring = "recurring"

	ScheduleInterval = "interval"
	ScheduleCron     = "cron"

	DetectHash   = "hash"
	DetectAlways = "always"
)

var (
	ErrInvalidURL       = errors.New("fetchurl: invalid URL or unsupported scheme")
	ErrUnsafeAddress    = errors.New("fetchurl: target address is blocked by SSRF policy")
	ErrTooManyRedirects = errors.New("fetchurl: too many redirects")
	ErrTooLarge         = errors.New("fetchurl: remote file exceeds maximum allowed size")
	ErrInvalidProxy     = errors.New("fetchurl: invalid proxy URL or blocked proxy address")
	ErrInvalidSchedule  = errors.New("fetchurl: invalid schedule configuration")
	ErrInvalidRequest   = errors.New("fetchurl: invalid request")
	ErrJobNotFound      = errors.New("fetchurl: job not found")
	ErrJobRunning       = errors.New("任务正在运行中")
	ErrStoreRequired    = errors.New("fetchurl: database store not configured")
)

var (
	prefixThisNet    = netip.MustParsePrefix("0.0.0.0/8")
	prefixReservedV4 = netip.MustParsePrefix("240.0.0.0/4")
	prefixNAT64      = netip.MustParsePrefix("64:ff9b::/96")
	addrAWSIMDSv6    = netip.MustParseAddr("fd00:ec2::254")
	addrAlibabaIMDS  = netip.MustParseAddr("100.100.100.200")
)

// Task represents the status snapshot of an in-memory / legacy remote URL fetch task.
type Task struct {
	ID        string `json:"id"`
	UserID    int64  `json:"user_id"`
	URL       string `json:"url"`
	MountID   string `json:"mount_id"`
	Path      string `json:"path"`
	Filename  string `json:"filename"`
	Status    string `json:"status"` // pending | running | done | error
	Loaded    int64  `json:"loaded"`
	Total     int64  `json:"total"`
	Error     string `json:"error,omitempty"`
	CreatedAt int64  `json:"created_at"`
	DoneAt    int64  `json:"done_at,omitempty"`
}

// Job represents a persistent one-shot or recurring URL fetch job.
type Job struct {
	ID            int64  `json:"id"`
	UserID        int64  `json:"user_id"`
	Name          string `json:"name"`
	URL           string `json:"url"`
	MountID       string `json:"mount_id"`
	Dir           string `json:"dir"`
	Filename      string `json:"filename"`
	Mode          string `json:"mode"` // "once" | "recurring"
	Enabled       bool   `json:"enabled"`
	ScheduleKind  string `json:"schedule_kind"` // "interval" | "cron"
	IntervalSec   int64  `json:"interval_sec"`
	CronExpr      string `json:"cron_expr"`
	DetectMode    string `json:"detect_mode"` // "hash" | "always"
	MaxRetries    int    `json:"max_retries"`
	RetryDelaySec int    `json:"retry_delay_sec"`
	ProxyMasked   string `json:"proxy_masked"`
	HasProxy      bool   `json:"has_proxy"`
	LastStatus    string `json:"last_status"`
	LastError     string `json:"last_error"`
	LastSHA256    string `json:"last_sha256"`
	LastSize      int64  `json:"last_size"`
	LastPath      string `json:"last_path"`
	LastRunAt     int64  `json:"last_run_at"`
	NextRunAt     int64  `json:"next_run_at"`
	RunCount      int64  `json:"run_count"`
	FailCount     int64  `json:"fail_count"`
	Running       bool   `json:"running"`
	Loaded        int64  `json:"loaded"`
	Total         int64  `json:"total"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}

// Run represents a single persisted execution record of a fetch job.
type Run struct {
	ID         int64  `json:"id"`
	JobID      *int64 `json:"job_id"`
	UserID     int64  `json:"user_id"`
	URL        string `json:"url"`
	MountID    string `json:"mount_id"`
	Path       string `json:"path"`
	Filename   string `json:"filename"`
	Status     string `json:"status"` // "running" | "success" | "unchanged" | "error"
	Attempts   int    `json:"attempts"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Error      string `json:"error"`
	Loaded     int64  `json:"loaded"`
	Total      int64  `json:"total"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`
}

// CreateJobReq contains parameters for creating a persistent fetch job.
type CreateJobReq struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	MountID       string `json:"mount_id"`
	Dir           string `json:"dir"`
	Filename      string `json:"filename"`
	Mode          string `json:"mode"`
	Enabled       *bool  `json:"enabled"`
	ScheduleKind  string `json:"schedule_kind"`
	IntervalSec   int64  `json:"interval_sec"`
	CronExpr      string `json:"cron_expr"`
	DetectMode    string `json:"detect_mode"`
	MaxRetries    *int   `json:"max_retries"`
	RetryDelaySec *int   `json:"retry_delay_sec"`
	ProxyURL      string `json:"proxy_url"`
	RunNow        *bool  `json:"run_now"`
}

// UpdateJobReq contains optional fields for updating a persistent fetch job.
type UpdateJobReq struct {
	Name          *string `json:"name"`
	URL           *string `json:"url"`
	MountID       *string `json:"mount_id"`
	Dir           *string `json:"dir"`
	Filename      *string `json:"filename"`
	Enabled       *bool   `json:"enabled"`
	ScheduleKind  *string `json:"schedule_kind"`
	IntervalSec   *int64  `json:"interval_sec"`
	CronExpr      *string `json:"cron_expr"`
	DetectMode    *string `json:"detect_mode"`
	MaxRetries    *int    `json:"max_retries"`
	RetryDelaySec *int    `json:"retry_delay_sec"`
	ProxyURL      *string `json:"proxy_url"`
	ClearProxy    *bool   `json:"clear_proxy"`
}

// ListJobsOpts filters and paginates persisted fetch jobs.
type ListJobsOpts struct {
	Mode   string
	Query  string
	Limit  int
	Offset int
}

type jobRow struct {
	ID            int64
	UserID        int64
	Name          string
	URL           string
	MountID       string
	Dir           string
	Filename      string
	Mode          string
	Enabled       bool
	ScheduleKind  string
	IntervalSec   int64
	CronExpr      string
	DetectMode    string
	MaxRetries    int
	RetryDelaySec int
	ProxyURLEnc   string
	LastStatus    string
	LastError     string
	LastSHA256    string
	LastETag      string
	LastModified  string
	LastSize      int64
	LastPath      string
	LastRunAt     int64
	NextRunAt     int64
	RunCount      int64
	FailCount     int64
	CreatedAt     int64
	UpdatedAt     int64
}

type liveProgress struct {
	jobID  int64
	runID  int64
	loaded atomic.Int64
	total  atomic.Int64
	cancel context.CancelFunc
	bridge *taskEntry
}

type taskEntry struct {
	id        string
	userID    int64
	url       string
	mountID   string
	createdAt int64

	loaded atomic.Int64
	total  atomic.Int64

	mu       sync.RWMutex
	path     string
	filename string
	status   string
	errMsg   string
	doneAt   int64
}

func (e *taskEntry) snapshot() Task {
	e.mu.RLock()
	t := Task{
		ID:        e.id,
		UserID:    e.userID,
		URL:       e.url,
		MountID:   e.mountID,
		Path:      e.path,
		Filename:  e.filename,
		Status:    e.status,
		Loaded:    e.loaded.Load(),
		Total:     e.total.Load(),
		Error:     e.errMsg,
		CreatedAt: e.createdAt,
		DoneAt:    e.doneAt,
	}
	e.mu.RUnlock()
	return t
}

func (e *taskEntry) setRunning() {
	e.mu.Lock()
	e.status = StatusRunning
	e.mu.Unlock()
}

func (e *taskEntry) setTarget(relPath, filename string) {
	e.mu.Lock()
	e.path = relPath
	e.filename = filename
	e.mu.Unlock()
}

func (e *taskEntry) markDone(loaded int64) {
	e.loaded.Store(loaded)
	e.total.Store(loaded)
	e.mu.Lock()
	e.status = StatusDone
	e.errMsg = ""
	e.doneAt = time.Now().Unix()
	e.mu.Unlock()
}

func (e *taskEntry) markError(err error) {
	e.mu.Lock()
	e.status = StatusError
	if err != nil {
		e.errMsg = err.Error()
	} else {
		e.errMsg = "unknown error"
	}
	e.doneAt = time.Now().Unix()
	e.mu.Unlock()
}

// Service manages SSRF-protected one-shot & recurring URL fetches into Cubby VFS mounts.
type Service struct {
	guard    *access.Guard
	maxBytes int64

	// OnBeforeOverwrite is an optional hook called before overwriting an existing target file.
	OnBeforeOverwrite func(ctx context.Context, p access.Principal, mountID, relPath string)
	// OnSaved is an optional hook invoked when a fetched file is successfully saved.
	OnSaved func(mountID, relPath, name string, size int64)

	allowLoopback     bool // unexported; enabled only in unit tests
	lookupIP          func(ctx context.Context, host string) ([]net.IPAddr, error)
	fetchTimeout      time.Duration
	retryScale        time.Duration // defaults to time.Second; overridden in unit tests
	schedulerInterval time.Duration // defaults to 15s; overridden in unit tests

	mu          sync.RWMutex
	db          *store.DB
	tempDir     string
	tasks       []*taskEntry            // chronological order, capped at maxStoredTasks
	byID        map[string]*taskEntry   // fast lookup for tasks in ring
	runningJobs map[int64]*liveProgress // keyed by jobID
	runningRuns map[int64]*liveProgress // keyed by runID
}

// New creates a URL fetch Service with the given per-file size limit (defaults to 512 MiB).
func New(guard *access.Guard, maxBytes int64) *Service {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	return &Service{
		guard:             guard,
		maxBytes:          maxBytes,
		tempDir:           os.TempDir(),
		fetchTimeout:      FetchTimeout,
		retryScale:        time.Second,
		schedulerInterval: defaultSchedulerTick,
		byID:              make(map[string]*taskEntry, maxStoredTasks),
		runningJobs:       make(map[int64]*liveProgress),
		runningRuns:       make(map[int64]*liveProgress),
	}
}

// NewWithStore creates a persistent URL fetch Service backed by SQLite and temp staging.
func NewWithStore(db *store.DB, guard *access.Guard, tempDir string, maxBytes int64) *Service {
	s := New(guard, maxBytes)
	s.SetDB(db, tempDir)
	return s
}

// SetDB attaches a SQLite store and staging temp directory (defaults to os.TempDir when empty).
func (s *Service) SetDB(db *store.DB, tempDir string) {
	s.mu.Lock()
	s.db = db
	if strings.TrimSpace(tempDir) != "" {
		s.tempDir = strings.TrimSpace(tempDir)
	} else {
		s.tempDir = os.TempDir()
	}
	s.mu.Unlock()
}

func (s *Service) getDB() *store.DB {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	return db
}

func (s *Service) getTempDir() string {
	s.mu.RLock()
	td := s.tempDir
	s.mu.RUnlock()
	if td == "" {
		return os.TempDir()
	}
	return td
}

// isSafeRemoteAddr rejects loopback, unspecified, link-local / cloud metadata,
// multicast, reserved/broadcast, and IPv4-mapped IPv6 variants of any blocked range.
func isSafeRemoteAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return false
	}
	if addr.Is4() {
		if prefixThisNet.Contains(addr) || prefixReservedV4.Contains(addr) || addr == addrAlibabaIMDS {
			return false
		}
		return true
	}
	if addr.Is6() {
		if addr.WithZone("") == addrAWSIMDSv6 {
			return false
		}
		if prefixNAT64.Contains(addr) {
			b := addr.As16()
			v4 := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			return isSafeRemoteAddr(v4)
		}
		return true
	}
	return false
}

// isSafeProxyAddr allows loopback (127.0.0.1/::1) and private LAN proxies (e.g. local Clash or LAN SOCKS5),
// while rejecting cloud metadata, link-local, multicast, reserved/broadcast, and unspecified addresses.
func isSafeProxyAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return false
	}
	if addr.Is4() {
		if prefixThisNet.Contains(addr) || prefixReservedV4.Contains(addr) || addr == addrAlibabaIMDS {
			return false
		}
		return true
	}
	if addr.Is6() {
		if addr.WithZone("") == addrAWSIMDSv6 {
			return false
		}
		if prefixNAT64.Contains(addr) {
			b := addr.As16()
			v4 := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
			return isSafeProxyAddr(v4)
		}
		return true
	}
	return false
}

func (s *Service) isAllowedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	unmapped := addr.Unmap()
	if s.allowLoopback && unmapped.IsLoopback() {
		return true
	}
	return isSafeRemoteAddr(unmapped)
}

func validateTargetURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty URL", ErrInvalidURL)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if err := validateParsedURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

func validateParsedURL(u *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: nil URL", ErrInvalidURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w: scheme %q not allowed", ErrInvalidURL, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: missing host", ErrInvalidURL)
	}
	if p := u.Port(); p != "" {
		portNum, err := strconv.Atoi(p)
		if err != nil || portNum < 1 || portNum > 65535 {
			return fmt.Errorf("%w: invalid port %q", ErrInvalidURL, p)
		}
	}
	return nil
}

func isMetadataHostname(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	switch h {
	case "metadata.google.internal", "metadata.goog", "instance-data", "metadata":
		return true
	}
	return false
}

// isObfuscatedIPLiteral catches non-canonical IPv4 encodings like 2130706433, 0x7f000001, 0177.0.0.1, 127.1.
func isObfuscatedIPLiteral(host string) bool {
	if host == "" || strings.Contains(host, ":") {
		return false
	}
	parts := strings.Split(host, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		if _, err := strconv.ParseUint(p, 0, 32); err != nil {
			return false
		}
	}
	// If it parses as a standard IP, netip.ParseAddr already handled it.
	_, err := netip.ParseAddr(host)
	return err != nil
}

// validateTargetHost validates a target URL host against SSRF rules even when using a proxy.
func (s *Service) validateTargetHost(ctx context.Context, host string) error {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return fmt.Errorf("%w: missing host", ErrInvalidURL)
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if !s.isAllowedAddr(ip) {
			return fmt.Errorf("%w: %s", ErrUnsafeAddress, ip)
		}
		return nil
	}
	if isObfuscatedIPLiteral(h) {
		return fmt.Errorf("%w: non-canonical IP host %q", ErrUnsafeAddress, host)
	}
	if isMetadataHostname(h) {
		return fmt.Errorf("%w: blocked host %q", ErrUnsafeAddress, host)
	}
	if !s.allowLoopback && (h == "localhost" || strings.HasSuffix(h, ".localhost")) {
		return fmt.Errorf("%w: blocked host %q", ErrUnsafeAddress, host)
	}
	// If a custom resolver is configured (e.g. in tests), validate resolved IPs.
	if s.lookupIP != nil {
		ips, err := s.lookupIP(ctx, h)
		if err == nil && len(ips) > 0 {
			for _, ipAddr := range ips {
				a, ok := netip.AddrFromSlice(ipAddr.IP)
				if !ok {
					return fmt.Errorf("%w: invalid resolved IP for %s", ErrUnsafeAddress, host)
				}
				if ipAddr.Zone != "" {
					a = a.WithZone(ipAddr.Zone)
				}
				if !s.isAllowedAddr(a) {
					return fmt.Errorf("%w: %s resolved to blocked IP %s", ErrUnsafeAddress, host, a)
				}
			}
		}
	}
	return nil
}

func validateProxyURL(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidProxy, err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("%w: unsupported proxy scheme %q", ErrInvalidProxy, u.Scheme)
	}
	u.Scheme = scheme
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: missing proxy host", ErrInvalidProxy)
	}
	if p := u.Port(); p != "" {
		portNum, err := strconv.Atoi(p)
		if err != nil || portNum < 1 || portNum > 65535 {
			return nil, fmt.Errorf("%w: invalid proxy port %q", ErrInvalidProxy, p)
		}
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isSafeProxyAddr(ip) {
			return nil, fmt.Errorf("%w: blocked proxy address %s", ErrInvalidProxy, ip)
		}
	} else {
		if isObfuscatedIPLiteral(host) {
			return nil, fmt.Errorf("%w: non-canonical proxy IP %q", ErrInvalidProxy, host)
		}
		if isMetadataHostname(host) {
			return nil, fmt.Errorf("%w: blocked proxy host %q", ErrInvalidProxy, host)
		}
	}
	return u, nil
}

// MaskProxyURL masks credentials in a proxy URL:
// "http://user:pass@host:7890" -> "http://***@host:7890"
// "http://host:7890"           -> "http://host:7890"
func MaskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	var b strings.Builder
	b.WriteString(scheme)
	b.WriteString("://")
	if u.User != nil {
		b.WriteString("***@")
	}
	b.WriteString(u.Host)
	if u.Path != "" && u.Path != "/" {
		b.WriteString(u.Path)
	}
	return b.String()
}

func (s *Service) encryptProxy(db *store.DB, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	enc, err := db.Encrypt([]byte(raw))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(enc), nil
}

func (s *Service) decryptProxy(db *store.DB, encB64 string) (string, error) {
	if encB64 == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(encB64)
	if err != nil {
		return "", err
	}
	plain, err := db.Decrypt(raw)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// safeProxyForwardDialer dials the proxy host itself while enforcing isSafeProxyAddr.
type safeProxyForwardDialer struct {
	dialer *net.Dialer
	lookup func(ctx context.Context, host string) ([]net.IPAddr, error)
}

func (d *safeProxyForwardDialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, addr)
}

func (d *safeProxyForwardDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidProxy, err)
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isSafeProxyAddr(ip) {
			return nil, fmt.Errorf("%w: %s", ErrInvalidProxy, ip)
		}
		return d.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	if isObfuscatedIPLiteral(host) || isMetadataHostname(host) {
		return nil, fmt.Errorf("%w: blocked proxy host %s", ErrInvalidProxy, host)
	}
	lookup := d.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ips, err := lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: no IP addresses resolved for proxy %s", ErrInvalidProxy, host)
	}
	validated := make([]netip.Addr, 0, len(ips))
	for _, ipAddr := range ips {
		a, ok := netip.AddrFromSlice(ipAddr.IP)
		if !ok {
			return nil, fmt.Errorf("%w: invalid resolved IP for proxy %s", ErrInvalidProxy, host)
		}
		if ipAddr.Zone != "" {
			a = a.WithZone(ipAddr.Zone)
		}
		if !isSafeProxyAddr(a) {
			return nil, fmt.Errorf("%w: proxy %s resolved to blocked IP %s", ErrInvalidProxy, host, a)
		}
		validated = append(validated, a)
	}
	var lastErr error
	for _, ip := range validated {
		conn, derr := d.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

func (s *Service) newHTTPClient() *http.Client {
	client, _ := s.newHTTPClientForProxy(nil)
	return client
}

func (s *Service) newHTTPClientForProxy(proxyURL *url.URL) (*http.Client, error) {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	lookup := s.lookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}

	transport := &http.Transport{
		Proxy:                 nil, // Never allow env HTTP_PROXY to bypass SSRF checks.
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	if proxyURL == nil {
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidURL, err)
			}
			// Fast path: host is already an IP literal.
			if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
				if !s.isAllowedAddr(ip) {
					return nil, fmt.Errorf("%w: %s", ErrUnsafeAddress, ip)
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}

			// Resolve host and validate EVERY returned IP before dialing any of them,
			// then dial the validated IP directly to defeat DNS rebinding.
			ips, err := lookup(ctx, host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%w: no IP addresses resolved for %s", ErrUnsafeAddress, host)
			}
			validated := make([]netip.Addr, 0, len(ips))
			for _, ipAddr := range ips {
				a, ok := netip.AddrFromSlice(ipAddr.IP)
				if !ok {
					return nil, fmt.Errorf("%w: invalid resolved IP for %s", ErrUnsafeAddress, host)
				}
				if ipAddr.Zone != "" {
					a = a.WithZone(ipAddr.Zone)
				}
				if !s.isAllowedAddr(a) {
					return nil, fmt.Errorf("%w: %s resolved to blocked IP %s", ErrUnsafeAddress, host, a)
				}
				validated = append(validated, a)
			}

			var lastErr error
			for _, ip := range validated {
				conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if derr == nil {
					return conn, nil
				}
				lastErr = derr
			}
			return nil, lastErr
		}
	} else {
		fwd := &safeProxyForwardDialer{dialer: dialer, lookup: lookup}
		switch strings.ToLower(proxyURL.Scheme) {
		case "http", "https":
			puCopy := *proxyURL
			transport.Proxy = http.ProxyURL(&puCopy)
			transport.DialContext = fwd.DialContext
		case "socks5", "socks5h":
			puCopy := *proxyURL
			puCopy.Scheme = strings.ToLower(puCopy.Scheme)
			socksDialer, err := proxy.FromURL(&puCopy, fwd)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidProxy, err)
			}
			transport.Proxy = nil
			transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, fmt.Errorf("%w: %v", ErrInvalidURL, err)
				}
				if err := s.validateTargetHost(ctx, host); err != nil {
					return nil, err
				}
				if cd, ok := socksDialer.(proxy.ContextDialer); ok {
					return cd.DialContext(ctx, network, addr)
				}
				return socksDialer.Dial(network, addr)
			}
		default:
			return nil, fmt.Errorf("%w: unsupported proxy scheme %q", ErrInvalidProxy, proxyURL.Scheme)
		}
	}

	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= MaxRedirects {
				return ErrTooManyRedirects
			}
			if err := validateParsedURL(req.URL); err != nil {
				return err
			}
			if err := s.validateTargetHost(req.Context(), req.URL.Hostname()); err != nil {
				return err
			}
			// Strip Authorization/Cookie headers on cross-origin redirects.
			if len(via) > 0 && !strings.EqualFold(via[0].URL.Host, req.URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}, nil
}

func validateExplicitFilename(filename string) (string, error) {
	explicitName := strings.TrimSpace(filename)
	if explicitName == "" {
		return "", nil
	}
	if strings.ContainsAny(explicitName, "/\\\x00") || strings.Contains(explicitName, "..") {
		return "", fmt.Errorf("%w: filename contains forbidden characters", vfs.ErrInvalidPath)
	}
	for _, r := range explicitName {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: filename contains control characters", vfs.ErrInvalidPath)
		}
	}
	cleanName, err := vfs.CleanRel(explicitName)
	if err != nil || cleanName == "" || strings.Contains(cleanName, "/") {
		return "", vfs.ErrInvalidPath
	}
	return cleanName, nil
}

func clampRetries(v int) int {
	if v < 0 {
		return 0
	}
	if v > maxAllowedRetries {
		return maxAllowedRetries
	}
	return v
}

func clampRetryDelay(v int) int {
	if v < minRetryDelaySec {
		return minRetryDelaySec
	}
	if v > maxRetryDelaySec {
		return maxRetryDelaySec
	}
	return v
}

func normalizeSchedule(mode, scheduleKind string, intervalSec int64, cronExpr string) (string, int64, string, error) {
	sk := strings.ToLower(strings.TrimSpace(scheduleKind))
	if sk == "" {
		sk = ScheduleInterval
	}
	if sk != ScheduleInterval && sk != ScheduleCron {
		return "", 0, "", fmt.Errorf("%w: unsupported schedule_kind %q", ErrInvalidSchedule, scheduleKind)
	}
	ce := strings.TrimSpace(cronExpr)
	isec := intervalSec
	if mode == ModeRecurring {
		if sk == ScheduleCron {
			if _, err := ParseCron(ce); err != nil {
				return "", 0, "", fmt.Errorf("%w: %v", ErrInvalidSchedule, err)
			}
			if isec <= 0 {
				isec = defaultIntervalSec
			}
		} else {
			if isec == 0 {
				isec = defaultIntervalSec
			} else if isec < minIntervalSec {
				isec = minIntervalSec
			}
		}
	} else {
		if isec <= 0 {
			isec = defaultIntervalSec
		} else if isec < minIntervalSec {
			isec = minIntervalSec
		}
	}
	return sk, isec, ce, nil
}

func computeNextRunAt(mode string, enabled bool, scheduleKind string, intervalSec int64, cronExpr string, from time.Time) int64 {
	if mode != ModeRecurring || !enabled {
		return 0
	}
	if scheduleKind == ScheduleCron {
		cs, err := ParseCron(cronExpr)
		if err != nil {
			return 0
		}
		next := cs.NextAfter(from)
		if next.IsZero() {
			return 0
		}
		return next.Unix()
	}
	if intervalSec < minIntervalSec {
		intervalSec = minIntervalSec
	}
	return from.Unix() + intervalSec
}

// Start validates principal permissions, target mount/dir, and URL synchronously,
// then launches a background fetch task streaming the remote file into storage.
// When a database store is attached via SetDB, it backs onto CreateJob; otherwise it uses
// the legacy in-memory 50-task ring buffer.
func (s *Service) Start(ctx context.Context, p access.Principal, rawURL, mountID, dir, filename string) (*Task, error) {
	if s.getDB() != nil {
		return s.StartWithOpts(ctx, p, CreateJobReq{
			URL:      rawURL,
			MountID:  mountID,
			Dir:      dir,
			Filename: filename,
			Mode:     ModeOnce,
		})
	}
	return s.startInMemory(ctx, p, rawURL, mountID, dir, filename, nil)
}

// StartWithOpts starts a one-shot (or requested) fetch using full CreateJobReq options.
// When a DB store is configured it persists via CreateJob and bridges live status into Task;
// otherwise it runs in-memory with optional proxy support.
func (s *Service) StartWithOpts(ctx context.Context, p access.Principal, req CreateJobReq) (*Task, error) {
	if s.getDB() == nil {
		var pu *url.URL
		if strings.TrimSpace(req.ProxyURL) != "" {
			var err error
			pu, err = validateProxyURL(req.ProxyURL)
			if err != nil {
				return nil, err
			}
		}
		return s.startInMemory(ctx, p, req.URL, req.MountID, req.Dir, req.Filename, pu)
	}

	if strings.TrimSpace(req.Mode) == "" {
		req.Mode = ModeOnce
	}
	if req.RunNow == nil {
		t := true
		req.RunNow = &t
	}

	entry := &taskEntry{
		id:        newTaskID(),
		userID:    p.UserID,
		status:    StatusPending,
		createdAt: time.Now().Unix(),
	}

	_, _, err := s.createJobInternal(ctx, p, req, entry)
	if err != nil {
		return nil, err
	}

	snap := entry.snapshot()
	return &snap, nil
}

func (s *Service) startInMemory(ctx context.Context, p access.Principal, rawURL, mountID, dir, filename string, proxyURL *url.URL) (*Task, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}

	u, err := validateTargetURL(rawURL)
	if err != nil {
		return nil, err
	}
	// Reject explicitly unsafe IP literals synchronously for fast feedback.
	if ip, parseErr := netip.ParseAddr(u.Hostname()); parseErr == nil {
		if !s.isAllowedAddr(ip) {
			return nil, fmt.Errorf("%w: %s", ErrUnsafeAddress, ip)
		}
	}

	cleanDir, err := vfs.CleanRel(dir)
	if err != nil {
		return nil, err
	}
	h, _, err := s.guard.ForUser(ctx, p, mountID, cleanDir, access.PermWrite)
	if err != nil {
		return nil, err
	}

	explicitName, err := validateExplicitFilename(filename)
	if err != nil {
		return nil, err
	}

	entry := &taskEntry{
		id:        newTaskID(),
		userID:    p.UserID,
		url:       u.String(),
		mountID:   mountID,
		filename:  explicitName,
		status:    StatusPending,
		createdAt: time.Now().Unix(),
	}
	if explicitName != "" {
		entry.path = joinRel(cleanDir, explicitName)
	}

	s.addTask(entry)
	snap := entry.snapshot()

	onSaved := s.OnSaved
	go s.runTask(entry, h, u.String(), mountID, cleanDir, explicitName, proxyURL, onSaved)

	return &snap, nil
}

func (s *Service) runTask(
	entry *taskEntry,
	h *access.Handle,
	targetURL string,
	mountID string,
	cleanDir string,
	explicitName string,
	proxyURL *url.URL,
	onSaved func(mountID, relPath, name string, size int64),
) {
	entry.setRunning()

	timeout := s.fetchTimeout
	if timeout <= 0 {
		timeout = FetchTimeout
	}
	fetchCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	client, err := s.newHTTPClientForProxy(proxyURL)
	if err != nil {
		entry.markError(err)
		return
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		entry.markError(err)
		return
	}
	req.Header.Set("User-Agent", "Cubby-Fetch/1.0")

	resp, err := client.Do(req)
	if err != nil {
		entry.markError(err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		entry.markError(fmt.Errorf("remote server returned HTTP %d %s", resp.StatusCode, resp.Status))
		return
	}
	if resp.ContentLength > s.maxBytes {
		entry.markError(fmt.Errorf("%w: content-length %d exceeds limit %d", ErrTooLarge, resp.ContentLength, s.maxBytes))
		return
	}
	if resp.ContentLength > 0 {
		entry.total.Store(resp.ContentLength)
	}

	baseName := deriveFilename(explicitName, resp)
	if err := ensureDirSegments(fetchCtx, h, cleanDir); err != nil {
		entry.markError(err)
		return
	}

	finalName, targetRel, err := resolveNonCollidingPath(fetchCtx, h, cleanDir, baseName)
	if err != nil {
		entry.markError(err)
		return
	}
	entry.setTarget(targetRel, finalName)

	wc, err := h.Create(fetchCtx, targetRel, resp.ContentLength)
	if err != nil {
		entry.markError(err)
		return
	}

	rollback := func() {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rbCancel()
		_ = h.RollbackCreate(rbCtx, targetRel)
	}

	limited := io.LimitReader(resp.Body, s.maxBytes+1)
	bp := vfs.BufPool.Get().(*[]byte)
	buf := *bp
	defer vfs.BufPool.Put(bp)

	var loaded int64
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			loaded += int64(n)
			if loaded > s.maxBytes {
				_ = wc.Close()
				rollback()
				entry.markError(fmt.Errorf("%w: exceeded limit of %d bytes", ErrTooLarge, s.maxBytes))
				return
			}
			if _, werr := wc.Write(buf[:n]); werr != nil {
				_ = wc.Close()
				rollback()
				entry.markError(werr)
				return
			}
			entry.loaded.Store(loaded)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = wc.Close()
			rollback()
			entry.markError(rerr)
			return
		}
	}

	if err := wc.Close(); err != nil {
		rollback()
		entry.markError(err)
		return
	}

	entry.markDone(loaded)
	if onSaved != nil {
		onSaved(mountID, targetRel, finalName, loaded)
	}
}

func (s *Service) addTask(entry *taskEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tasks) >= maxStoredTasks {
		oldest := s.tasks[0]
		delete(s.byID, oldest.id)
		s.tasks = append(s.tasks[1:], entry)
	} else {
		s.tasks = append(s.tasks, entry)
	}
	s.byID[entry.id] = entry
}

// List returns task snapshots visible to userID (all tasks when isAdmin is true),
// ordered newest first, capped at the latest 50 tasks in the service ring.
func (s *Service) List(userID int64, isAdmin bool) []Task {
	s.mu.RLock()
	entries := make([]*taskEntry, len(s.tasks))
	copy(entries, s.tasks)
	s.mu.RUnlock()

	out := make([]Task, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if !isAdmin && e.userID != userID {
			continue
		}
		out = append(out, e.snapshot())
	}
	return out
}

// Get returns a single task snapshot if it exists and is accessible by userID/isAdmin.
func (s *Service) Get(id string, userID int64, isAdmin bool) (*Task, bool) {
	s.mu.RLock()
	e, ok := s.byID[id]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if !isAdmin && e.userID != userID {
		return nil, false
	}
	snap := e.snapshot()
	return &snap, true
}

// --- Persistent Fetch Job CRUD & Execution Engine ---

// CreateJob validates and persists a new fetch job (one-shot or recurring),
// optionally starting an immediate background run.
func (s *Service) CreateJob(ctx context.Context, p access.Principal, req CreateJobReq) (*Job, *Run, error) {
	return s.createJobInternal(ctx, p, req, nil)
}

func (s *Service) createJobInternal(ctx context.Context, p access.Principal, req CreateJobReq, bridge *taskEntry) (*Job, *Run, error) {
	if p.IsAnonymous {
		return nil, nil, access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return nil, nil, ErrStoreRequired
	}

	u, err := validateTargetURL(req.URL)
	if err != nil {
		return nil, nil, err
	}
	if err := s.validateTargetHost(ctx, u.Hostname()); err != nil {
		return nil, nil, err
	}

	proxyParsed, err := validateProxyURL(req.ProxyURL)
	if err != nil {
		return nil, nil, err
	}
	proxyPlain := ""
	if proxyParsed != nil {
		proxyPlain = proxyParsed.String()
	}
	proxyEnc, err := s.encryptProxy(db, proxyPlain)
	if err != nil {
		return nil, nil, err
	}

	mountID := strings.TrimSpace(req.MountID)
	if mountID == "" {
		return nil, nil, fmt.Errorf("%w: mount_id required", ErrInvalidRequest)
	}
	cleanDir, err := vfs.CleanRel(req.Dir)
	if err != nil {
		return nil, nil, err
	}
	h, _, err := s.guard.ForUser(ctx, p, mountID, cleanDir, access.PermWrite)
	if err != nil {
		return nil, nil, err
	}

	cleanFilename, err := validateExplicitFilename(req.Filename)
	if err != nil {
		return nil, nil, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = ModeOnce
	}
	if mode != ModeOnce && mode != ModeRecurring {
		return nil, nil, fmt.Errorf("%w: invalid mode %q", ErrInvalidRequest, req.Mode)
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	scheduleKind, intervalSec, cronExpr, err := normalizeSchedule(mode, req.ScheduleKind, req.IntervalSec, req.CronExpr)
	if err != nil {
		return nil, nil, err
	}

	detectMode := strings.ToLower(strings.TrimSpace(req.DetectMode))
	if detectMode == "" {
		detectMode = DetectHash
	}
	if detectMode != DetectHash && detectMode != DetectAlways {
		return nil, nil, fmt.Errorf("%w: invalid detect_mode %q", ErrInvalidRequest, req.DetectMode)
	}

	maxRetries := defaultMaxRetries
	if req.MaxRetries != nil {
		maxRetries = clampRetries(*req.MaxRetries)
	}
	retryDelaySec := defaultRetryDelaySec
	if req.RetryDelaySec != nil {
		retryDelaySec = clampRetryDelay(*req.RetryDelaySec)
	}

	now := time.Now()
	nowUnix := now.Unix()
	nextRunAt := computeNextRunAt(mode, enabled, scheduleKind, intervalSec, cronExpr, now)

	enabledInt := 0
	if enabled {
		enabledInt = 1
	}

	name := strings.TrimSpace(req.Name)
	res, err := db.WriteExec(ctx, `
		INSERT INTO fetch_jobs(
			user_id, name, url, mount_id, dir, filename, mode, enabled,
			schedule_kind, interval_sec, cron_expr, detect_mode,
			max_retries, retry_delay_sec, proxy_url_enc,
			next_run_at, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, p.UserID, name, u.String(), mountID, cleanDir, cleanFilename, mode, enabledInt,
		scheduleKind, intervalSec, cronExpr, detectMode,
		maxRetries, retryDelaySec, proxyEnc,
		nextRunAt, nowUnix, nowUnix)
	if err != nil {
		return nil, nil, err
	}
	jobID, err := res.LastInsertId()
	if err != nil {
		return nil, nil, err
	}

	row := jobRow{
		ID:            jobID,
		UserID:        p.UserID,
		Name:          name,
		URL:           u.String(),
		MountID:       mountID,
		Dir:           cleanDir,
		Filename:      cleanFilename,
		Mode:          mode,
		Enabled:       enabled,
		ScheduleKind:  scheduleKind,
		IntervalSec:   intervalSec,
		CronExpr:      cronExpr,
		DetectMode:    detectMode,
		MaxRetries:    maxRetries,
		RetryDelaySec: retryDelaySec,
		ProxyURLEnc:   proxyEnc,
		NextRunAt:     nextRunAt,
		CreatedAt:     nowUnix,
		UpdatedAt:     nowUnix,
	}

	runNow := mode == ModeOnce
	if req.RunNow != nil {
		runNow = *req.RunNow
	}

	if bridge != nil {
		bridge.url = row.URL
		bridge.mountID = row.MountID
		if row.Filename != "" {
			bridge.setTarget(joinRel(row.Dir, row.Filename), row.Filename)
		}
		s.addTask(bridge)
	}

	var run *Run
	if runNow {
		run, err = s.startJobRun(context.Background(), p, h, row, bridge, nil)
		if err != nil {
			job := s.rowToJob(db, row)
			return &job, nil, err
		}
		row.LastStatus = RunStatusRunning
	}

	job := s.rowToJob(db, row)
	if runNow && !job.Running {
		if fresh, ferr := s.loadJobRow(context.Background(), db, row.ID); ferr == nil {
			job = s.rowToJob(db, fresh)
		}
	}
	return &job, run, nil
}

// UpdateJob modifies an existing fetch job after checking ownership, write permissions, and validation rules.
func (s *Service) UpdateJob(ctx context.Context, p access.Principal, id int64, req UpdateJobReq) (*Job, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return nil, ErrStoreRequired
	}

	row, err := s.loadJobRow(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if !p.IsAdmin() && row.UserID != p.UserID {
		return nil, access.ErrForbidden
	}

	wasEnabled := row.Enabled
	targetChanged := false
	scheduleChanged := false

	if req.Name != nil {
		row.Name = strings.TrimSpace(*req.Name)
	}
	if req.URL != nil {
		u, uerr := validateTargetURL(*req.URL)
		if uerr != nil {
			return nil, uerr
		}
		if err := s.validateTargetHost(ctx, u.Hostname()); err != nil {
			return nil, err
		}
		if u.String() != row.URL {
			targetChanged = true
		}
		row.URL = u.String()
	}
	if req.MountID != nil {
		m := strings.TrimSpace(*req.MountID)
		if m == "" {
			return nil, fmt.Errorf("%w: mount_id required", ErrInvalidRequest)
		}
		if m != row.MountID {
			targetChanged = true
		}
		row.MountID = m
	}
	if req.Dir != nil {
		cleanDir, derr := vfs.CleanRel(*req.Dir)
		if derr != nil {
			return nil, derr
		}
		if cleanDir != row.Dir {
			targetChanged = true
		}
		row.Dir = cleanDir
	}
	if req.Filename != nil {
		fn, ferr := validateExplicitFilename(*req.Filename)
		if ferr != nil {
			return nil, ferr
		}
		if fn != row.Filename {
			targetChanged = true
		}
		row.Filename = fn
	}
	if req.Enabled != nil {
		row.Enabled = *req.Enabled
	}
	if req.ScheduleKind != nil {
		row.ScheduleKind = *req.ScheduleKind
		scheduleChanged = true
	}
	if req.IntervalSec != nil {
		row.IntervalSec = *req.IntervalSec
		scheduleChanged = true
	}
	if req.CronExpr != nil {
		row.CronExpr = *req.CronExpr
		scheduleChanged = true
	}
	if req.DetectMode != nil {
		dm := strings.ToLower(strings.TrimSpace(*req.DetectMode))
		if dm != DetectHash && dm != DetectAlways {
			return nil, fmt.Errorf("%w: invalid detect_mode %q", ErrInvalidRequest, *req.DetectMode)
		}
		row.DetectMode = dm
	}
	if req.MaxRetries != nil {
		row.MaxRetries = clampRetries(*req.MaxRetries)
	}
	if req.RetryDelaySec != nil {
		row.RetryDelaySec = clampRetryDelay(*req.RetryDelaySec)
	}
	if req.ClearProxy != nil && *req.ClearProxy {
		row.ProxyURLEnc = ""
	} else if req.ProxyURL != nil {
		trimmedProxy := strings.TrimSpace(*req.ProxyURL)
		if trimmedProxy != "" {
			pu, perr := validateProxyURL(trimmedProxy)
			if perr != nil {
				return nil, perr
			}
			enc, eerr := s.encryptProxy(db, pu.String())
			if eerr != nil {
				return nil, eerr
			}
			row.ProxyURLEnc = enc
		}
	}

	// Re-validate write permission on effective mount/dir.
	if _, _, err := s.guard.ForUser(ctx, p, row.MountID, row.Dir, access.PermWrite); err != nil {
		return nil, err
	}

	// Re-validate effective schedule.
	sk, isec, ce, err := normalizeSchedule(row.Mode, row.ScheduleKind, row.IntervalSec, row.CronExpr)
	if err != nil {
		return nil, err
	}
	row.ScheduleKind = sk
	row.IntervalSec = isec
	row.CronExpr = ce

	now := time.Now()
	row.UpdatedAt = now.Unix()
	if row.Mode != ModeRecurring || !row.Enabled {
		row.NextRunAt = 0
	} else if scheduleChanged || !wasEnabled || row.NextRunAt <= 0 {
		row.NextRunAt = computeNextRunAt(row.Mode, row.Enabled, row.ScheduleKind, row.IntervalSec, row.CronExpr, now)
	}

	if targetChanged {
		row.LastSHA256 = ""
		row.LastETag = ""
		row.LastModified = ""
		row.LastPath = ""
	}

	enabledInt := 0
	if row.Enabled {
		enabledInt = 1
	}

	_, err = db.WriteExec(ctx, `
		UPDATE fetch_jobs SET
			name = ?, url = ?, mount_id = ?, dir = ?, filename = ?,
			enabled = ?, schedule_kind = ?, interval_sec = ?, cron_expr = ?,
			detect_mode = ?, max_retries = ?, retry_delay_sec = ?, proxy_url_enc = ?,
			last_sha256 = ?, last_etag = ?, last_modified = ?, last_path = ?,
			next_run_at = ?, updated_at = ?
		WHERE id = ?
	`, row.Name, row.URL, row.MountID, row.Dir, row.Filename,
		enabledInt, row.ScheduleKind, row.IntervalSec, row.CronExpr,
		row.DetectMode, row.MaxRetries, row.RetryDelaySec, row.ProxyURLEnc,
		row.LastSHA256, row.LastETag, row.LastModified, row.LastPath,
		row.NextRunAt, row.UpdatedAt, row.ID)
	if err != nil {
		return nil, err
	}

	job := s.rowToJob(db, row)
	return &job, nil
}

// DeleteJob deletes a fetch job (and cancels any in-flight run for it).
func (s *Service) DeleteJob(ctx context.Context, p access.Principal, id int64) error {
	if p.IsAnonymous {
		return access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return ErrStoreRequired
	}

	row, err := s.loadJobRow(ctx, db, id)
	if err != nil {
		return err
	}
	if !p.IsAdmin() && row.UserID != p.UserID {
		return access.ErrForbidden
	}

	s.mu.RLock()
	lp := s.runningJobs[id]
	var cancel context.CancelFunc
	if lp != nil {
		cancel = lp.cancel
	}
	s.mu.RUnlock()
	if cancel != nil {
		cancel()
	}

	_, err = db.WriteExec(ctx, "DELETE FROM fetch_jobs WHERE id = ?", id)
	return err
}

// GetJob returns a single fetch job with masked proxy and live progress overlay.
func (s *Service) GetJob(ctx context.Context, p access.Principal, id int64) (*Job, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return nil, ErrStoreRequired
	}

	row, err := s.loadJobRow(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if !p.IsAdmin() && row.UserID != p.UserID {
		return nil, access.ErrForbidden
	}

	job := s.rowToJob(db, row)
	return &job, nil
}

// ListJobs lists fetch jobs visible to p with optional mode/query filtering and pagination.
func (s *Service) ListJobs(ctx context.Context, p access.Principal, opts ListJobsOpts) ([]Job, int, bool, error) {
	if p.IsAnonymous {
		return nil, 0, false, access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return nil, 0, false, ErrStoreRequired
	}

	where := "WHERE 1=1"
	var args []any
	if !p.IsAdmin() {
		where += " AND user_id = ?"
		args = append(args, p.UserID)
	}
	if mode := strings.ToLower(strings.TrimSpace(opts.Mode)); mode != "" {
		where += " AND mode = ?"
		args = append(args, mode)
	}
	if kw := strings.TrimSpace(opts.Query); kw != "" {
		like := "%" + kw + "%"
		where += " AND (name LIKE ? OR url LIKE ? OR filename LIKE ? OR dir LIKE ? OR mount_id LIKE ?)"
		args = append(args, like, like, like, like, like)
	}

	var total int
	if err := db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM fetch_jobs "+where, args...).Scan(&total); err != nil {
		return nil, 0, false, err
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}

	q := `
		SELECT id, user_id, name, url, mount_id, dir, filename, mode, enabled,
		       schedule_kind, interval_sec, cron_expr, detect_mode,
		       max_retries, retry_delay_sec, proxy_url_enc,
		       last_status, last_error, last_sha256, last_etag, last_modified,
		       last_size, last_path, last_run_at, next_run_at, run_count, fail_count,
		       created_at, updated_at
		FROM fetch_jobs ` + where + `
		ORDER BY updated_at DESC, id DESC
		LIMIT ? OFFSET ?
	`
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := db.Read.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()

	out := make([]Job, 0)
	for rows.Next() {
		r, err := scanJobRow(rows)
		if err != nil {
			return nil, 0, false, err
		}
		out = append(out, s.rowToJob(db, r))
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	hasMore := offset+len(out) < total
	return out, total, hasMore, nil
}

// TriggerJob manually launches an immediate background run for the given job ID.
func (s *Service) TriggerJob(ctx context.Context, p access.Principal, id int64) (*Run, error) {
	if p.IsAnonymous {
		return nil, access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return nil, ErrStoreRequired
	}

	row, err := s.loadJobRow(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if !p.IsAdmin() && row.UserID != p.UserID {
		return nil, access.ErrForbidden
	}

	h, _, err := s.guard.ForUser(ctx, p, row.MountID, row.Dir, access.PermWrite)
	if err != nil {
		return nil, err
	}

	return s.startJobRun(context.Background(), p, h, row, nil, nil)
}

// ListRuns lists execution run history visible to p, optionally filtered by jobID.
func (s *Service) ListRuns(ctx context.Context, p access.Principal, jobID *int64, limit, offset int) ([]Run, int, bool, error) {
	if p.IsAnonymous {
		return nil, 0, false, access.ErrUnauthenticated
	}
	db := s.getDB()
	if db == nil {
		return nil, 0, false, ErrStoreRequired
	}

	where := "WHERE 1=1"
	var args []any
	if !p.IsAdmin() {
		where += " AND user_id = ?"
		args = append(args, p.UserID)
	}
	if jobID != nil {
		where += " AND job_id = ?"
		args = append(args, *jobID)
	}

	var total int
	if err := db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM fetch_runs "+where, args...).Scan(&total); err != nil {
		return nil, 0, false, err
	}

	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}

	q := `
		SELECT id, job_id, user_id, url, mount_id, path, filename, status,
		       attempts, size, sha256, error, started_at, finished_at
		FROM fetch_runs ` + where + `
		ORDER BY id DESC
		LIMIT ? OFFSET ?
	`
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := db.Read.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()

	out := make([]Run, 0)
	for rows.Next() {
		var r Run
		var jid sql.NullInt64
		if err := rows.Scan(
			&r.ID, &jid, &r.UserID, &r.URL, &r.MountID, &r.Path, &r.Filename,
			&r.Status, &r.Attempts, &r.Size, &r.SHA256, &r.Error, &r.StartedAt, &r.FinishedAt,
		); err != nil {
			return nil, 0, false, err
		}
		if jid.Valid {
			v := jid.Int64
			r.JobID = &v
		}
		s.overlayRunLiveProgress(&r)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	hasMore := offset+len(out) < total
	return out, total, hasMore, nil
}

// StartScheduler starts the background recurring fetch scheduler loop (every 15s, up to 4 concurrent runs)
// and stops cleanly when ctx is canceled.
func (s *Service) StartScheduler(ctx context.Context) {
	interval := s.schedulerInterval
	if interval <= 0 {
		interval = defaultSchedulerTick
	}

	// Recover any stale "running" records left behind by an unclean process exit.
	s.recoverStaleRuns(ctx)

	go func() {
		sem := make(chan struct{}, maxConcurrentScheduled)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.runDueJobs(ctx, sem)
			}
		}
	}()
}

func (s *Service) recoverStaleRuns(ctx context.Context) {
	db := s.getDB()
	if db == nil {
		return
	}
	now := time.Now().Unix()
	s.mu.RLock()
	active := len(s.runningJobs)
	s.mu.RUnlock()
	if active > 0 {
		return
	}
	_, _ = db.WriteExec(ctx,
		"UPDATE fetch_runs SET status = ?, error = ?, finished_at = ? WHERE status = ?",
		RunStatusError, "interrupted by server restart", now, RunStatusRunning,
	)
	_, _ = db.WriteExec(ctx,
		"UPDATE fetch_jobs SET last_status = ?, last_error = ?, updated_at = ? WHERE last_status = ?",
		RunStatusError, "interrupted by server restart", now, RunStatusRunning,
	)
}

func (s *Service) runDueJobs(ctx context.Context, sem chan struct{}) {
	db := s.getDB()
	if db == nil {
		return
	}

	now := time.Now()
	nowUnix := now.Unix()
	rows, err := db.Read.QueryContext(ctx, `
		SELECT id, user_id, name, url, mount_id, dir, filename, mode, enabled,
		       schedule_kind, interval_sec, cron_expr, detect_mode,
		       max_retries, retry_delay_sec, proxy_url_enc,
		       last_status, last_error, last_sha256, last_etag, last_modified,
		       last_size, last_path, last_run_at, next_run_at, run_count, fail_count,
		       created_at, updated_at
		FROM fetch_jobs
		WHERE mode = ? AND enabled = 1 AND next_run_at > 0 AND next_run_at <= ?
		ORDER BY next_run_at ASC, id ASC
	`, ModeRecurring, nowUnix)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("fetchurl scheduler query failed", "err", err)
		}
		return
	}

	var due []jobRow
	for rows.Next() {
		r, serr := scanJobRow(rows)
		if serr != nil {
			continue
		}
		due = append(due, r)
	}
	_ = rows.Close()

	for _, job := range due {
		if ctx.Err() != nil {
			return
		}

		// Skip if already running so we never overlap executions.
		s.mu.RLock()
		_, busy := s.runningJobs[job.ID]
		s.mu.RUnlock()
		if busy {
			continue
		}

		nextRun := computeNextRunAt(job.Mode, job.Enabled, job.ScheduleKind, job.IntervalSec, job.CronExpr, now)

		u, uerr := db.GetUserByID(ctx, job.UserID)
		if uerr != nil {
			slog.Warn("fetchurl scheduler user lookup failed", "job_id", job.ID, "user_id", job.UserID, "err", uerr)
			continue
		}
		if u == nil || u.Disabled {
			// Advance next_run_at so disabled users are not re-polled every tick.
			_, _ = db.WriteExec(ctx, "UPDATE fetch_jobs SET next_run_at = ?, updated_at = ? WHERE id = ?", nextRun, nowUnix, job.ID)
			continue
		}

		// Advance next_run_at before launching so subsequent ticks do not re-trigger this cycle.
		_, _ = db.WriteExec(ctx, "UPDATE fetch_jobs SET next_run_at = ?, updated_at = ? WHERE id = ?", nextRun, nowUnix, job.ID)

		p := access.Principal{
			UserID:   u.ID,
			Username: u.Username,
			Role:     u.Role,
		}
		h, _, herr := s.guard.ForUser(ctx, p, job.MountID, job.Dir, access.PermWrite)
		if herr != nil {
			errMsg := herr.Error()
			_, _ = db.WriteExec(ctx, `
				INSERT INTO fetch_runs(job_id, user_id, url, mount_id, path, filename, status, attempts, size, sha256, error, started_at, finished_at)
				VALUES(?, ?, ?, ?, ?, ?, ?, 1, 0, '', ?, ?, ?)
			`, job.ID, job.UserID, job.URL, job.MountID, job.LastPath, job.Filename, RunStatusError, errMsg, nowUnix, nowUnix)
			_, _ = db.WriteExec(ctx, `
				UPDATE fetch_jobs
				SET last_status = ?, last_error = ?, last_run_at = ?, run_count = run_count + 1, fail_count = fail_count + 1, updated_at = ?
				WHERE id = ?
			`, RunStatusError, errMsg, nowUnix, nowUnix, job.ID)
			s.pruneRuns(ctx, db)
			continue
		}

		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}

		_, serr := s.startJobRun(ctx, p, h, job, nil, func() { <-sem })
		if serr != nil {
			<-sem
		}
	}
}

func (s *Service) startJobRun(
	parentCtx context.Context,
	p access.Principal,
	h *access.Handle,
	job jobRow,
	bridge *taskEntry,
	onDone func(),
) (*Run, error) {
	db := s.getDB()
	if db == nil {
		return nil, ErrStoreRequired
	}

	// Atomically claim the job running slot to prevent concurrent overlapping runs.
	lp := &liveProgress{
		jobID:  job.ID,
		bridge: bridge,
	}
	s.mu.Lock()
	if _, busy := s.runningJobs[job.ID]; busy {
		s.mu.Unlock()
		return nil, ErrJobRunning
	}
	s.runningJobs[job.ID] = lp
	s.mu.Unlock()

	releaseOnSetupErr := func() {
		s.mu.Lock()
		delete(s.runningJobs, job.ID)
		if lp.runID > 0 {
			delete(s.runningRuns, lp.runID)
		}
		s.mu.Unlock()
	}

	now := time.Now().Unix()
	initPath := job.LastPath
	if initPath == "" && job.Filename != "" {
		initPath = joinRel(job.Dir, job.Filename)
	}
	res, err := db.WriteExec(context.Background(), `
		INSERT INTO fetch_runs(job_id, user_id, url, mount_id, path, filename, status, attempts, size, sha256, error, started_at, finished_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, 1, 0, '', '', ?, 0)
	`, job.ID, job.UserID, job.URL, job.MountID, initPath, job.Filename, RunStatusRunning, now)
	if err != nil {
		releaseOnSetupErr()
		return nil, err
	}
	runID, err := res.LastInsertId()
	if err != nil {
		releaseOnSetupErr()
		return nil, err
	}
	_, _ = db.WriteExec(context.Background(),
		"UPDATE fetch_jobs SET last_status = ?, last_error = '', updated_at = ? WHERE id = ?",
		RunStatusRunning, now, job.ID,
	)

	timeout := s.fetchTimeout
	if timeout <= 0 {
		timeout = FetchTimeout
	}
	fetchCtx, cancel := context.WithTimeout(parentCtx, timeout)

	s.mu.Lock()
	lp.runID = runID
	lp.cancel = cancel
	s.runningRuns[runID] = lp
	s.mu.Unlock()

	// Capture hooks on caller goroutine to avoid data races with concurrent hook mutation.
	onBeforeOverwrite := s.OnBeforeOverwrite
	onSaved := s.OnSaved

	jid := job.ID
	run := &Run{
		ID:        runID,
		JobID:     &jid,
		UserID:    job.UserID,
		URL:       job.URL,
		MountID:   job.MountID,
		Path:      initPath,
		Filename:  job.Filename,
		Status:    RunStatusRunning,
		Attempts:  1,
		StartedAt: now,
	}

	go func() {
		defer cancel()
		if onDone != nil {
			defer onDone()
		}
		s.executeJobRun(fetchCtx, db, p, h, job, runID, lp, onBeforeOverwrite, onSaved)
	}()

	return run, nil
}

func (s *Service) executeJobRun(
	fetchCtx context.Context,
	db *store.DB,
	p access.Principal,
	h *access.Handle,
	job jobRow,
	runID int64,
	lp *liveProgress,
	onBeforeOverwrite func(ctx context.Context, p access.Principal, mountID, relPath string),
	onSaved func(mountID, relPath, name string, size int64),
) {
	// Always remove live tracking AFTER DB state has been finalized.
	defer func() {
		s.mu.Lock()
		if cur, ok := s.runningJobs[job.ID]; ok && cur == lp {
			delete(s.runningJobs, job.ID)
		}
		delete(s.runningRuns, runID)
		s.mu.Unlock()
	}()

	if lp.bridge != nil {
		lp.bridge.setRunning()
	}

	finishError := func(attempts int, err error) {
		msg := "unknown error"
		if err != nil {
			msg = err.Error()
		}
		now := time.Now().Unix()
		_, _ = db.WriteExec(context.Background(), `
			UPDATE fetch_runs SET status = ?, attempts = ?, error = ?, finished_at = ?
			WHERE id = ?
		`, RunStatusError, attempts, msg, now, runID)
		_, _ = db.WriteExec(context.Background(), `
			UPDATE fetch_jobs
			SET last_status = ?, last_error = ?, last_run_at = ?, run_count = run_count + 1, fail_count = fail_count + 1, updated_at = ?
			WHERE id = ?
		`, RunStatusError, msg, now, now, job.ID)
		s.pruneRuns(context.Background(), db)
		if lp.bridge != nil {
			lp.bridge.markError(err)
		}
	}

	finishUnchanged := func(attempts int, targetRel, finalName string, size int64, sha, etag, lastMod string) {
		now := time.Now().Unix()
		lp.loaded.Store(size)
		lp.total.Store(size)
		_, _ = db.WriteExec(context.Background(), `
			UPDATE fetch_runs
			SET status = ?, attempts = ?, path = ?, filename = ?, size = ?, sha256 = ?, error = '', finished_at = ?
			WHERE id = ?
		`, RunStatusUnchanged, attempts, targetRel, finalName, size, sha, now, runID)
		_, _ = db.WriteExec(context.Background(), `
			UPDATE fetch_jobs
			SET last_status = ?, last_error = '', last_sha256 = ?, last_etag = ?, last_modified = ?,
			    last_size = ?, last_path = ?, last_run_at = ?, run_count = run_count + 1, fail_count = 0, updated_at = ?
			WHERE id = ?
		`, RunStatusUnchanged, sha, etag, lastMod, size, targetRel, now, now, job.ID)
		s.pruneRuns(context.Background(), db)
		if lp.bridge != nil {
			lp.bridge.setTarget(targetRel, finalName)
			lp.bridge.markDone(size)
		}
	}

	finishSuccess := func(attempts int, targetRel, finalName string, size int64, sha, etag, lastMod string) {
		now := time.Now().Unix()
		lp.loaded.Store(size)
		lp.total.Store(size)
		_, _ = db.WriteExec(context.Background(), `
			UPDATE fetch_runs
			SET status = ?, attempts = ?, path = ?, filename = ?, size = ?, sha256 = ?, error = '', finished_at = ?
			WHERE id = ?
		`, RunStatusSuccess, attempts, targetRel, finalName, size, sha, now, runID)
		_, _ = db.WriteExec(context.Background(), `
			UPDATE fetch_jobs
			SET last_status = ?, last_error = '', last_sha256 = ?, last_etag = ?, last_modified = ?,
			    last_size = ?, last_path = ?, last_run_at = ?, run_count = run_count + 1, fail_count = 0, updated_at = ?
			WHERE id = ?
		`, RunStatusSuccess, sha, etag, lastMod, size, targetRel, now, now, job.ID)
		s.pruneRuns(context.Background(), db)
		if lp.bridge != nil {
			lp.bridge.setTarget(targetRel, finalName)
			lp.bridge.markDone(size)
		}
	}

	targetURL, err := validateTargetURL(job.URL)
	if err != nil {
		finishError(1, err)
		return
	}
	if err := s.validateTargetHost(fetchCtx, targetURL.Hostname()); err != nil {
		finishError(1, err)
		return
	}

	var proxyURL *url.URL
	if job.ProxyURLEnc != "" {
		plainProxy, derr := s.decryptProxy(db, job.ProxyURLEnc)
		if derr != nil {
			finishError(1, fmt.Errorf("%w: decrypt proxy failed", ErrInvalidProxy))
			return
		}
		pu, perr := validateProxyURL(plainProxy)
		if perr != nil {
			finishError(1, perr)
			return
		}
		proxyURL = pu
	}

	client, err := s.newHTTPClientForProxy(proxyURL)
	if err != nil {
		finishError(1, err)
		return
	}
	defer client.CloseIdleConnections()

	maxRetries := clampRetries(job.MaxRetries)
	retryDelaySec := clampRetryDelay(job.RetryDelaySec)
	maxAttempts := maxRetries + 1

	// Determine whether we can safely send conditional HTTP headers (If-None-Match / If-Modified-Since).
	useConditional := false
	if job.DetectMode == DetectHash && (job.LastETag != "" || job.LastModified != "") {
		checkPath := job.LastPath
		if checkPath == "" && job.Filename != "" {
			checkPath = joinRel(job.Dir, job.Filename)
		}
		if checkPath == "" {
			useConditional = true
		} else {
			_, serr := h.Stat(fetchCtx, checkPath)
			if serr == nil || errors.Is(serr, access.ErrForbidden) {
				useConditional = true
			}
		}
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			shift := attempt - 2
			if shift > 10 {
				shift = 10
			}
			delaySec := int64(retryDelaySec) * (1 << shift)
			if delaySec > maxRetryDelaySec {
				delaySec = maxRetryDelaySec
			}
			scale := s.retryScale
			if scale <= 0 {
				scale = time.Second
			}
			delay := time.Duration(delaySec) * scale

			lp.loaded.Store(0)
			lp.total.Store(0)
			if lp.bridge != nil {
				lp.bridge.loaded.Store(0)
				lp.bridge.total.Store(0)
			}
			_, _ = db.WriteExec(context.Background(), "UPDATE fetch_runs SET attempts = ? WHERE id = ?", attempt, runID)

			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-fetchCtx.Done():
				timer.Stop()
				finishError(attempt, fetchCtx.Err())
				return
			}
		}

		req, rerr := http.NewRequestWithContext(fetchCtx, http.MethodGet, targetURL.String(), nil)
		if rerr != nil {
			finishError(attempt, rerr)
			return
		}
		req.Header.Set("User-Agent", "Cubby-Fetch/1.0")
		if useConditional {
			if job.LastETag != "" {
				req.Header.Set("If-None-Match", job.LastETag)
			}
			if job.LastModified != "" {
				req.Header.Set("If-Modified-Since", job.LastModified)
			}
		}

		resp, derr := client.Do(req)
		if derr != nil {
			lastErr = derr
			if isPermanentFetchErr(derr) || fetchCtx.Err() != nil {
				finishError(attempt, derr)
				return
			}
			if attempt < maxAttempts {
				continue
			}
			finishError(attempt, derr)
			return
		}

		// Handle HTTP 304 Not Modified directly as unchanged.
		if resp.StatusCode == http.StatusNotModified && job.DetectMode == DetectHash {
			respETag := strings.TrimSpace(resp.Header.Get("ETag"))
			if respETag == "" {
				respETag = job.LastETag
			}
			respLastMod := strings.TrimSpace(resp.Header.Get("Last-Modified"))
			if respLastMod == "" {
				respLastMod = job.LastModified
			}
			_ = resp.Body.Close()

			targetRel := job.LastPath
			finalName := job.Filename
			if finalName == "" && targetRel != "" {
				finalName = path.Base(targetRel)
			}
			finishUnchanged(attempt, targetRel, finalName, job.LastSize, job.LastSHA256, respETag, respLastMod)
			return
		}

		// Handle non-2xx HTTP status codes.
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			httpErr := fmt.Errorf("remote server returned HTTP %d %s", resp.StatusCode, resp.Status)
			_ = resp.Body.Close()
			lastErr = httpErr
			retryable := resp.StatusCode >= 500 ||
				resp.StatusCode == http.StatusRequestTimeout ||
				resp.StatusCode == http.StatusTooManyRequests
			if retryable && attempt < maxAttempts && fetchCtx.Err() == nil {
				continue
			}
			finishError(attempt, httpErr)
			return
		}

		if resp.ContentLength > s.maxBytes {
			_ = resp.Body.Close()
			finishError(attempt, fmt.Errorf("%w: content-length %d exceeds limit %d", ErrTooLarge, resp.ContentLength, s.maxBytes))
			return
		}
		if resp.ContentLength > 0 {
			lp.total.Store(resp.ContentLength)
			if lp.bridge != nil {
				lp.bridge.total.Store(resp.ContentLength)
			}
		}

		respETag := strings.TrimSpace(resp.Header.Get("ETag"))
		respLastMod := strings.TrimSpace(resp.Header.Get("Last-Modified"))
		baseName := deriveFilenameForJob(job.Filename, resp)

		tmpPath, loaded, gotSHA, dlErr, dlRetryable := s.stageBodyToTemp(resp.Body, lp)
		_ = resp.Body.Close()
		if dlErr != nil {
			lastErr = dlErr
			if dlRetryable && attempt < maxAttempts && fetchCtx.Err() == nil {
				continue
			}
			finishError(attempt, dlErr)
			return
		}

		// We have a complete staged temp file; clean it up when done.
		cleanupTemp := func() {
			if tmpPath != "" {
				_ = os.Remove(tmpPath)
				tmpPath = ""
			}
		}

		// Determine final target path.
		var finalName, targetRel string
		if job.Mode == ModeRecurring || job.Filename != "" {
			finalName = baseName
			targetRel = joinRel(job.Dir, finalName)
		} else {
			var cerr error
			finalName, targetRel, cerr = resolveNonCollidingUnderscorePath(fetchCtx, h, job.Dir, baseName)
			if cerr != nil {
				cleanupTemp()
				finishError(attempt, cerr)
				return
			}
		}

		_, statErr := h.Stat(fetchCtx, targetRel)
		targetExists := statErr == nil

		// Hash Probe comparison when detect_mode == "hash".
		if job.DetectMode == DetectHash && targetExists {
			existingSHA := ""
			if job.LastSHA256 != "" && (job.LastPath == "" || job.LastPath == targetRel) {
				existingSHA = job.LastSHA256
			} else {
				if diskSHA, herr := hashExistingFile(fetchCtx, h, targetRel); herr == nil {
					existingSHA = diskSHA
				}
			}
			if existingSHA != "" && strings.EqualFold(gotSHA, existingSHA) {
				cleanupTemp()
				finishUnchanged(attempt, targetRel, finalName, loaded, gotSHA, respETag, respLastMod)
				return
			}
		}

		// Snapshot previous version before overwriting an existing file.
		if targetExists && onBeforeOverwrite != nil {
			onBeforeOverwrite(fetchCtx, p, job.MountID, targetRel)
		}

		if err := ensureDirSegments(fetchCtx, h, job.Dir); err != nil {
			cleanupTemp()
			finishError(attempt, err)
			return
		}

		written, werr := writeTempToVFS(fetchCtx, h, tmpPath, targetRel, loaded, !targetExists)
		cleanupTemp()
		if werr != nil {
			finishError(attempt, werr)
			return
		}

		if onSaved != nil {
			onSaved(job.MountID, targetRel, finalName, written)
		}
		finishSuccess(attempt, targetRel, finalName, written, gotSHA, respETag, respLastMod)
		return
	}

	finishError(maxAttempts, lastErr)
}

func isPermanentFetchErr(err error) bool {
	return errors.Is(err, ErrInvalidURL) ||
		errors.Is(err, ErrUnsafeAddress) ||
		errors.Is(err, ErrTooManyRedirects) ||
		errors.Is(err, ErrTooLarge) ||
		errors.Is(err, ErrInvalidProxy)
}

func (s *Service) stageBodyToTemp(body io.Reader, lp *liveProgress) (tmpPath string, loaded int64, shaHex string, err error, retryable bool) {
	tempDir := s.getTempDir()
	if mkErr := os.MkdirAll(tempDir, 0o700); mkErr != nil {
		return "", 0, "", mkErr, false
	}
	tmpFile, createErr := os.CreateTemp(tempDir, "cubby-fetch-*.tmp")
	if createErr != nil {
		return "", 0, "", createErr, false
	}
	tmpPath = tmpFile.Name()

	removeTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	hasher := sha256.New()
	limited := io.LimitReader(body, s.maxBytes+1)
	bp := vfs.BufPool.Get().(*[]byte)
	buf := *bp
	defer vfs.BufPool.Put(bp)

	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			loaded += int64(n)
			if loaded > s.maxBytes {
				removeTmp()
				return "", 0, "", fmt.Errorf("%w: exceeded limit of %d bytes", ErrTooLarge, s.maxBytes), false
			}
			if _, werr := tmpFile.Write(buf[:n]); werr != nil {
				removeTmp()
				return "", 0, "", werr, false
			}
			_, _ = hasher.Write(buf[:n])
			lp.loaded.Store(loaded)
			if lp.bridge != nil {
				lp.bridge.loaded.Store(loaded)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			removeTmp()
			return "", 0, "", rerr, true
		}
	}

	if cerr := tmpFile.Close(); cerr != nil {
		_ = os.Remove(tmpPath)
		return "", 0, "", cerr, false
	}
	lp.total.Store(loaded)
	if lp.bridge != nil {
		lp.bridge.total.Store(loaded)
	}
	return tmpPath, loaded, hex.EncodeToString(hasher.Sum(nil)), nil, false
}

func writeTempToVFS(ctx context.Context, h *access.Handle, tmpPath, targetRel string, size int64, rollbackOnErr bool) (int64, error) {
	f, err := os.Open(tmpPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	wc, err := h.Create(ctx, targetRel, size)
	if err != nil {
		return 0, err
	}

	rollback := func() {
		if !rollbackOnErr {
			return
		}
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rbCancel()
		_ = h.RollbackCreate(rbCtx, targetRel)
	}

	written, cerr := vfs.CopyBuffered(wc, f)
	if cerr != nil {
		_ = wc.Close()
		rollback()
		return 0, cerr
	}
	if err := wc.Close(); err != nil {
		rollback()
		return 0, err
	}
	return written, nil
}

func hashExistingFile(ctx context.Context, h *access.Handle, relPath string) (string, error) {
	rc, err := h.Open(ctx, relPath)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	hasher := sha256.New()
	if _, err := vfs.CopyBuffered(hasher, rc); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func (s *Service) pruneRuns(ctx context.Context, db *store.DB) {
	var thresholdID int64
	err := db.Read.QueryRowContext(ctx,
		"SELECT id FROM fetch_runs ORDER BY id DESC LIMIT 1 OFFSET ?",
		maxStoredRuns-1,
	).Scan(&thresholdID)
	if err == nil && thresholdID > 0 {
		_, _ = db.WriteExec(ctx, "DELETE FROM fetch_runs WHERE id < ?", thresholdID)
	}
}

// --- DB Row Scan & Live Progress Helpers ---

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJobRow(sc rowScanner) (jobRow, error) {
	var r jobRow
	var enabled int
	err := sc.Scan(
		&r.ID, &r.UserID, &r.Name, &r.URL, &r.MountID, &r.Dir, &r.Filename,
		&r.Mode, &enabled, &r.ScheduleKind, &r.IntervalSec, &r.CronExpr,
		&r.DetectMode, &r.MaxRetries, &r.RetryDelaySec, &r.ProxyURLEnc,
		&r.LastStatus, &r.LastError, &r.LastSHA256, &r.LastETag, &r.LastModified,
		&r.LastSize, &r.LastPath, &r.LastRunAt, &r.NextRunAt,
		&r.RunCount, &r.FailCount, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return jobRow{}, err
	}
	r.Enabled = enabled != 0
	return r, nil
}

func (s *Service) loadJobRow(ctx context.Context, db *store.DB, id int64) (jobRow, error) {
	row, err := scanJobRow(db.Read.QueryRowContext(ctx, `
		SELECT id, user_id, name, url, mount_id, dir, filename, mode, enabled,
		       schedule_kind, interval_sec, cron_expr, detect_mode,
		       max_retries, retry_delay_sec, proxy_url_enc,
		       last_status, last_error, last_sha256, last_etag, last_modified,
		       last_size, last_path, last_run_at, next_run_at, run_count, fail_count,
		       created_at, updated_at
		FROM fetch_jobs
		WHERE id = ?
	`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return jobRow{}, ErrJobNotFound
	}
	return row, err
}

func (s *Service) rowToJob(db *store.DB, r jobRow) Job {
	proxyMasked := ""
	hasProxy := r.ProxyURLEnc != ""
	if hasProxy && db != nil {
		if plain, err := s.decryptProxy(db, r.ProxyURLEnc); err == nil {
			proxyMasked = MaskProxyURL(plain)
		}
	}

	job := Job{
		ID:            r.ID,
		UserID:        r.UserID,
		Name:          r.Name,
		URL:           r.URL,
		MountID:       r.MountID,
		Dir:           r.Dir,
		Filename:      r.Filename,
		Mode:          r.Mode,
		Enabled:       r.Enabled,
		ScheduleKind:  r.ScheduleKind,
		IntervalSec:   r.IntervalSec,
		CronExpr:      r.CronExpr,
		DetectMode:    r.DetectMode,
		MaxRetries:    r.MaxRetries,
		RetryDelaySec: r.RetryDelaySec,
		ProxyMasked:   proxyMasked,
		HasProxy:      hasProxy,
		LastStatus:    r.LastStatus,
		LastError:     r.LastError,
		LastSHA256:    r.LastSHA256,
		LastSize:      r.LastSize,
		LastPath:      r.LastPath,
		LastRunAt:     r.LastRunAt,
		NextRunAt:     r.NextRunAt,
		RunCount:      r.RunCount,
		FailCount:     r.FailCount,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}

	s.mu.RLock()
	lp := s.runningJobs[r.ID]
	s.mu.RUnlock()
	if lp != nil {
		job.Running = true
		job.LastStatus = RunStatusRunning
		job.Loaded = lp.loaded.Load()
		job.Total = lp.total.Load()
	}
	return job
}

func (s *Service) overlayRunLiveProgress(r *Run) {
	s.mu.RLock()
	lp := s.runningRuns[r.ID]
	s.mu.RUnlock()
	if lp != nil {
		r.Status = RunStatusRunning
		r.Loaded = lp.loaded.Load()
		r.Total = lp.total.Load()
		return
	}
	if r.Status == RunStatusSuccess || r.Status == RunStatusUnchanged {
		r.Loaded = r.Size
		r.Total = r.Size
	}
}

// --- Path & Filename Helpers ---

func ensureDirSegments(ctx context.Context, h *access.Handle, cleanDir string) error {
	if cleanDir == "" {
		return nil
	}
	parts := strings.Split(cleanDir, "/")
	cur := ""
	for _, seg := range parts {
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		if err := h.Mkdir(ctx, cur); err != nil && !errors.Is(err, vfs.ErrExist) {
			return err
		}
	}
	return nil
}

func deriveFilename(explicitName string, resp *http.Response) string {
	if explicitName != "" {
		return sanitizeFilename(explicitName)
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if fn := strings.TrimSpace(params["filename"]); fn != "" {
				if clean := sanitizeFilenameOrEmpty(fn); clean != "" {
					return clean
				}
			}
		}
	}
	if resp.Request != nil && resp.Request.URL != nil {
		p := resp.Request.URL.Path
		if unesc, err := url.PathUnescape(p); err == nil {
			p = unesc
		}
		base := path.Base(p)
		if base != "" && base != "/" && base != "." && base != ".." {
			if clean := sanitizeFilenameOrEmpty(base); clean != "" {
				return clean
			}
		}
	}
	name := "download"
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err == nil {
			if exts, err := mime.ExtensionsByType(mt); err == nil && len(exts) > 0 {
				name += exts[0]
			}
		}
	}
	return name
}

func deriveFilenameForJob(explicitName string, resp *http.Response) string {
	if explicitName != "" {
		if clean := sanitizeFilenameOrEmpty(explicitName); clean != "" {
			return clean
		}
	}
	if resp != nil {
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if _, params, err := mime.ParseMediaType(cd); err == nil {
				if fn := strings.TrimSpace(params["filename"]); fn != "" {
					if clean := sanitizeFilenameOrEmpty(fn); clean != "" {
						return clean
					}
				}
			}
		}
		if resp.Request != nil && resp.Request.URL != nil {
			p := resp.Request.URL.Path
			if unesc, err := url.PathUnescape(p); err == nil {
				p = unesc
			}
			base := path.Base(p)
			if base != "" && base != "/" && base != "." && base != ".." {
				if clean := sanitizeFilenameOrEmpty(base); clean != "" {
					return clean
				}
			}
		}
	}
	return "downloaded-file"
}

func sanitizeFilename(raw string) string {
	if out := sanitizeFilenameOrEmpty(raw); out != "" {
		return out
	}
	return "download"
}

func sanitizeFilenameOrEmpty(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	s = path.Base(s)
	if s == "" || s == "." || s == "/" || s == ".." {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r == 0 || r == '/' || r == '\\' || r == ':' || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), " .")
	if out == "" {
		return ""
	}
	if len(out) > 180 {
		ext := path.Ext(out)
		if len(ext) > 16 {
			ext = ""
		}
		stem := out[:len(out)-len(ext)]
		maxStem := 180 - len(ext)
		for maxStem > 0 && !utf8.RuneStart(stem[maxStem]) {
			maxStem--
		}
		out = strings.TrimRight(stem[:maxStem], " .") + ext
		if out == "" {
			return ""
		}
	}
	clean, err := vfs.CleanRel(out)
	if err != nil || clean == "" || strings.Contains(clean, "/") {
		// Handle Windows reserved names (CON, NUL, etc.) by prefixing safely.
		prefixed := "file_" + out
		clean2, err2 := vfs.CleanRel(prefixed)
		if err2 != nil || clean2 == "" || strings.Contains(clean2, "/") {
			return ""
		}
		return clean2
	}
	return clean
}

func resolveNonCollidingPath(ctx context.Context, h *access.Handle, cleanDir, name string) (string, string, error) {
	cand := joinRel(cleanDir, name)
	if _, err := h.Stat(ctx, cand); err != nil {
		if errors.Is(err, vfs.ErrNotFound) || errors.Is(err, access.ErrForbidden) {
			return name, cand, nil
		}
		return "", "", err
	}

	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i <= 100; i++ {
		nextName := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		nextRel := joinRel(cleanDir, nextName)
		if _, err := h.Stat(ctx, nextRel); err != nil {
			if errors.Is(err, vfs.ErrNotFound) || errors.Is(err, access.ErrForbidden) {
				return nextName, nextRel, nil
			}
			return "", "", err
		}
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	nextName := fmt.Sprintf("%s_%s%s", stem, hex.EncodeToString(rnd[:]), ext)
	return nextName, joinRel(cleanDir, nextName), nil
}

func resolveNonCollidingUnderscorePath(ctx context.Context, h *access.Handle, cleanDir, name string) (string, string, error) {
	cand := joinRel(cleanDir, name)
	if _, err := h.Stat(ctx, cand); err != nil {
		if errors.Is(err, vfs.ErrNotFound) || errors.Is(err, access.ErrForbidden) {
			return name, cand, nil
		}
		return "", "", err
	}

	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" {
		stem = name
		ext = ""
	}
	for i := 1; i <= 1000; i++ {
		nextName := fmt.Sprintf("%s_%d%s", stem, i, ext)
		nextRel := joinRel(cleanDir, nextName)
		if _, err := h.Stat(ctx, nextRel); err != nil {
			if errors.Is(err, vfs.ErrNotFound) || errors.Is(err, access.ErrForbidden) {
				return nextName, nextRel, nil
			}
			return "", "", err
		}
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	nextName := fmt.Sprintf("%s_%s%s", stem, hex.EncodeToString(rnd[:]), ext)
	return nextName, joinRel(cleanDir, nextName), nil
}

func joinRel(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func newTaskID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
