package localsend

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/ipv4"
	"golang.org/x/time/rate"

	"github.com/fipot/cubby/internal/access"
	"github.com/fipot/cubby/internal/auth"
	"github.com/fipot/cubby/internal/config"
	"github.com/fipot/cubby/internal/share"
	"github.com/fipot/cubby/internal/store"
	"github.com/fipot/cubby/internal/vfs"
)

const (
	MulticastGroup = "224.0.0.167"
	ProtocolVer    = "2.1"
)

type DeviceInfo struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	DeviceModel string `json:"deviceModel"`
	DeviceType  string `json:"deviceType"`
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	Download    bool   `json:"download"`
	Announce    bool   `json:"announce,omitempty"`
}

type Peer struct {
	ID          string `json:"id"` // fingerprint
	Alias       string `json:"alias"`
	DeviceModel string `json:"device_model"`
	DeviceType  string `json:"device_type"`
	IP          string `json:"ip"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	LastSeen    int64  `json:"last_seen"`
}

type FileMeta struct {
	ID       string `json:"id"`
	FileName string `json:"fileName"`
	Size     int64  `json:"size"`
	FileType string `json:"fileType"`
	SHA256   string `json:"sha256,omitempty"`
	Preview  string `json:"preview,omitempty"`
}

type PrepareUploadReq struct {
	Info  DeviceInfo          `json:"info"`
	Files map[string]FileMeta `json:"files"`
}

type PrepareUploadResp struct {
	SessionID string            `json:"sessionId"`
	Files     map[string]string `json:"files"`
}

type Settings struct {
	Enabled    bool   `json:"enabled"`
	Alias      string `json:"alias"`
	Port       int    `json:"port"`
	PIN        string `json:"pin"`
	AutoAccept bool   `json:"auto_accept"`
	InboxMount string `json:"inbox_mount"`
	InboxDir   string `json:"inbox_dir"`
}

type PendingRequest struct {
	ID        string     `json:"id"`
	Sender    DeviceInfo `json:"sender"`
	SenderIP  string     `json:"sender_ip"`
	Files     []FileMeta `json:"files"`
	CreatedAt int64      `json:"created_at"`
	decision  chan bool
}

type incomingSession struct {
	id         string
	sender     DeviceInfo
	senderIP   string
	files      map[string]FileMeta
	tokens     map[string]string
	savedPaths []string
	canceled   bool
	createdAt  time.Time
}

type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type Service struct {
	cfg      *config.Config
	db       *store.DB
	guard    *access.Guard
	shareSvc *share.Service

	mu              sync.RWMutex
	settings        Settings
	fingerprint     string
	tlsCert         tls.Certificate
	running         bool
	multicastActive bool
	listenAddr      string
	httpSrv         *http.Server
	cancelRun       context.CancelFunc

	peers    map[string]*Peer
	sessions map[string]*incomingSession
	pending  map[string]*PendingRequest
	subs     map[chan Event]struct{}

	limiter       *auth.IPRateLimiter
	client        *http.Client
	discClient    *http.Client
	allowLoopback bool // test-only; production always rejects loopback peer IPs
}

func New(cfg *config.Config, db *store.DB, guard *access.Guard, shareSvc *share.Service) (*Service, error) {
	cert, fp, err := loadOrCreateCert(cfg.LocalSendDir())
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg:         cfg,
		db:          db,
		guard:       guard,
		shareSvc:    shareSvc,
		fingerprint: fp,
		tlsCert:     cert,
		settings: Settings{
			Enabled:    cfg.LocalSend.Enabled,
			Alias:      cfg.LocalSend.Alias,
			Port:       cfg.LocalSend.Port,
			PIN:        cfg.LocalSend.PIN,
			AutoAccept: cfg.LocalSend.AutoAccept,
			InboxMount: cfg.LocalSend.InboxMount,
			InboxDir:   cfg.LocalSend.InboxDir,
		},
		peers:    make(map[string]*Peer),
		sessions: make(map[string]*incomingSession),
		pending:  make(map[string]*PendingRequest),
		subs:     make(map[chan Event]struct{}),
		limiter:  auth.NewIPRateLimiter(rate.Every(time.Second), 20, rate.Every(50*time.Millisecond), 200),
		client: &http.Client{
			Timeout: 0,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // LocalSend peers use self-signed ECDSA certs
			},
		},
		discClient: &http.Client{
			Timeout: 4 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		},
	}
	s.loadSettingsFromDB(context.Background())
	return s, nil
}

func (s *Service) loadSettingsFromDB(ctx context.Context) {
	if s.db == nil {
		return
	}
	m, err := s.db.GetAllSettings(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := m["localsend.enabled"]; ok {
		s.settings.Enabled = v == "true" || v == "1"
	}
	if v := m["localsend.alias"]; v != "" {
		s.settings.Alias = v
	}
	if v := m["localsend.port"]; v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 && p <= 65535 {
			s.settings.Port = p
		}
	}
	if v, ok := m["localsend.pin"]; ok {
		s.settings.PIN = v
	}
	if v, ok := m["localsend.auto_accept"]; ok {
		s.settings.AutoAccept = v == "true" || v == "1"
	}
}

func (s *Service) Settings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *Service) Fingerprint() string { return s.fingerprint }

func (s *Service) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

func (s *Service) MulticastActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.multicastActive
}

// LANIPs returns non-loopback IPv4 addresses of this server (filtering out Docker virtual bridges when real LAN IPs exist).
func (s *Service) LANIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var primary, fallback []string
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		isVirtual := strings.HasPrefix(ifi.Name, "docker") || strings.HasPrefix(ifi.Name, "br-") || strings.HasPrefix(ifi.Name, "veth")
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			if isVirtual {
				fallback = append(fallback, v4.String())
			} else {
				primary = append(primary, v4.String())
			}
		}
	}
	if len(primary) > 0 {
		return primary
	}
	return fallback
}

func (s *Service) RemovePeer(id string) {
	s.mu.Lock()
	delete(s.peers, id)
	s.mu.Unlock()
	s.broadcast(Event{Type: "peers", Data: s.ListPeers()})
}

// ScanNow triggers an immediate multicast announcement across all LAN interfaces and pings known peers.
func (s *Service) ScanNow(ctx context.Context) {
	go s.broadcastMulticast(true)
	for _, p := range s.ListPeers() {
		go func(peer Peer) {
			cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = s.RegisterPeer(cctx, peer.IP, peer.Port)
		}(p)
	}
}

func (s *Service) ListenAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.listenAddr
}

func (s *Service) UpdateSettings(ctx context.Context, next Settings) error {
	s.mu.Lock()
	wasRunning := s.running
	oldPort := s.settings.Port
	oldMount := s.settings.InboxMount
	oldDir := s.settings.InboxDir
	if next.Alias == "" {
		next.Alias = "Cubby"
	}
	if next.Port <= 0 || next.Port > 65535 {
		next.Port = 53317
	}
	if next.InboxMount == "" {
		if oldMount != "" {
			next.InboxMount = oldMount
		} else if s.cfg != nil && s.cfg.LocalSend.InboxMount != "" {
			next.InboxMount = s.cfg.LocalSend.InboxMount
		} else {
			next.InboxMount = "store"
		}
	}
	if next.InboxDir == "" {
		if oldDir != "" {
			next.InboxDir = oldDir
		} else {
			next.InboxDir = "/inbox/localsend"
		}
	}
	s.settings = next
	s.mu.Unlock()

	if s.db != nil {
		_ = s.db.SetSetting(ctx, "localsend.enabled", strconv.FormatBool(next.Enabled))
		_ = s.db.SetSetting(ctx, "localsend.alias", next.Alias)
		_ = s.db.SetSetting(ctx, "localsend.port", strconv.Itoa(next.Port))
		_ = s.db.SetSetting(ctx, "localsend.pin", next.PIN)
		_ = s.db.SetSetting(ctx, "localsend.auto_accept", strconv.FormatBool(next.AutoAccept))
	}

	if next.Enabled && (!wasRunning || oldPort != next.Port) {
		s.Stop()
		return s.Start(context.Background(), fmt.Sprintf(":%d", next.Port), true)
	}
	if !next.Enabled && wasRunning {
		s.Stop()
		return nil
	}
	if next.Enabled && wasRunning {
		go s.broadcastMulticast(true)
	}
	return nil
}

func (s *Service) deviceInfo(announce bool) DeviceInfo {
	s.mu.RLock()
	st := s.settings
	s.mu.RUnlock()
	return DeviceInfo{
		Alias:       st.Alias,
		Version:     ProtocolVer,
		DeviceModel: "Cubby",
		DeviceType:  "headless",
		Fingerprint: s.fingerprint,
		Port:        st.Port,
		Protocol:    "https",
		Download:    false,
		Announce:    announce,
	}
}

// Start starts the LocalSend HTTPS server (and optional UDP multicast discovery).
func (s *Service) Start(parentCtx context.Context, addr string, enableMulticast bool) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	if addr == "" {
		addr = fmt.Sprintf(":%d", s.settings.Port)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("localsend listen %s: %w", addr, err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	s.listenAddr = ln.Addr().String()
	s.settings.Port = actualPort

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/localsend/v2/register", s.handleRegister)
	mux.HandleFunc("GET /api/localsend/v2/info", s.handleInfo)
	mux.HandleFunc("POST /api/localsend/v2/prepare-upload", s.handlePrepareUpload)
	mux.HandleFunc("POST /api/localsend/v2/upload", s.handleUpload)
	mux.HandleFunc("POST /api/localsend/v2/cancel", s.handleCancel)

	tlsLn := tls.NewListener(ln, &tls.Config{
		Certificates: []tls.Certificate{s.tlsCert},
		MinVersion:   tls.VersionTLS12,
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 15 * time.Second}
	ctx, cancel := context.WithCancel(parentCtx)
	s.httpSrv = srv
	s.cancelRun = cancel
	s.running = true
	s.mu.Unlock()

	go func() {
		if err := srv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("localsend https server stopped", "err", err)
		}
	}()

	if enableMulticast {
		go s.runMulticast(ctx)
	}
	go s.prunePeersLoop(ctx)

	slog.Info("LocalSend v2.2 server listening", "addr", s.listenAddr, "fingerprint", s.fingerprint[:12])
	return nil
}

func (s *Service) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	cancel := s.cancelRun
	srv := s.httpSrv
	s.running = false
	s.httpSrv = nil
	s.cancelRun = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if srv != nil {
		ctx, c := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(ctx)
		c()
	}
}

// --- Protocol v2.2 HTTP Handlers ---

func (s *Service) handleInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.deviceInfo(false))
}

func (s *Service) handleRegister(w http.ResponseWriter, r *http.Request) {
	var info DeviceInfo
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&info); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	ip := auth.ClientIP(r)
	if info.Fingerprint != "" && info.Fingerprint != s.fingerprint {
		s.upsertPeer(info, ip)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.deviceInfo(false))
}

func (s *Service) handlePrepareUpload(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if ok, _ := s.limiter.Allow(ip); !ok {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return
	}

	st := s.Settings()
	if st.PIN != "" {
		gotPIN := r.URL.Query().Get("pin")
		if gotPIN != st.PIN {
			s.limiter.RecordFailure(ip)
			http.Error(w, "invalid pin", http.StatusUnauthorized)
			return
		}
	}

	var req PrepareUploadReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		http.Error(w, "invalid prepare-upload json", http.StatusBadRequest)
		return
	}
	if len(req.Files) == 0 {
		http.Error(w, "no files", http.StatusBadRequest)
		return
	}
	if req.Info.Fingerprint != "" && req.Info.Fingerprint != s.fingerprint {
		s.upsertPeer(req.Info, ip)
	}

	// Sanitize every incoming filename immediately and reject invalid negative sizes
	sanitized := make(map[string]FileMeta, len(req.Files))
	fileList := make([]FileMeta, 0, len(req.Files))
	for fid, fm := range req.Files {
		if fm.Size < 0 {
			http.Error(w, "invalid file size", http.StatusBadRequest)
			return
		}
		fm.ID = fid
		fm.FileName = SanitizeFileName(fm.FileName)
		sanitized[fid] = fm
		fileList = append(fileList, fm)
	}

	sessionID := randHex(16)

	// If not auto-accept, notify web UI via SSE and wait up to 60 seconds
	if !st.AutoAccept {
		pr := &PendingRequest{
			ID:        sessionID,
			Sender:    req.Info,
			SenderIP:  ip,
			Files:     fileList,
			CreatedAt: time.Now().Unix(),
			decision:  make(chan bool, 1),
		}
		s.mu.Lock()
		s.pending[sessionID] = pr
		s.mu.Unlock()
		s.broadcast(Event{Type: "incoming_request", Data: pr})

		accepted := false
		timer := time.NewTimer(60 * time.Second)
		select {
		case accepted = <-pr.decision:
		case <-timer.C:
		case <-r.Context().Done():
		}
		timer.Stop()

		s.mu.Lock()
		delete(s.pending, sessionID)
		s.mu.Unlock()
		s.broadcast(Event{Type: "pending", Data: s.ListPending()})

		if !accepted {
			http.Error(w, "rejected or timed out", http.StatusForbidden)
			return
		}
	}

	tokens := make(map[string]string, len(sanitized))
	for fid, fm := range sanitized {
		// LocalSend v2 sends text messages inline via FileMeta.Preview with no subsequent /upload call.
		if fm.Preview != "" && strings.HasPrefix(strings.ToLower(fm.FileType), "text/") {
			s.saveIncomingText(r.Context(), req.Info, ip, fm)
			continue
		}
		tokens[fid] = randHex(16)
	}
	if len(tokens) == 0 {
		// Pure text transfer already accepted and saved
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sess := &incomingSession{
		id:        sessionID,
		sender:    req.Info,
		senderIP:  ip,
		files:     sanitized,
		tokens:    tokens,
		createdAt: time.Now(),
	}
	s.mu.Lock()
	s.sessions[sessionID] = sess
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(PrepareUploadResp{
		SessionID: sessionID,
		Files:     tokens,
	})
}

func (s *Service) handleUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sessionID := q.Get("sessionId")
	fileID := q.Get("fileId")
	token := q.Get("token")

	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok || sess.canceled {
		s.mu.Unlock()
		http.Error(w, "session not found", http.StatusBadRequest)
		return
	}
	wantTok, tokOK := sess.tokens[fileID]
	if !tokOK || wantTok != token {
		s.mu.Unlock()
		http.Error(w, "invalid token", http.StatusForbidden)
		return
	}
	// Single-use token consumption under lock; evict session when all tokens are consumed.
	delete(sess.tokens, fileID)
	fm := sess.files[fileID]
	senderInfo := sess.sender
	senderIP := sess.senderIP
	if len(sess.tokens) == 0 {
		delete(s.sessions, sessionID)
	}
	s.mu.Unlock()

	transferID := sessionID + ":" + fileID
	emitErr := func(msg string) {
		s.broadcast(Event{
			Type: "transfer_error",
			Data: map[string]any{
				"id":        transferID,
				"direction": "receive",
				"session":   sessionID,
				"peer":      senderInfo.Alias,
				"file":      fm.FileName,
				"error":     msg,
			},
		})
	}

	st := s.Settings()
	inboxSub := strings.Trim(st.InboxDir, "/")
	if inboxSub == "" {
		inboxSub = "inbox/localsend"
	}
	h, err := s.guard.ForManaged(r.Context(), inboxSub, access.PermAll)
	if err != nil {
		emitErr(err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	saveName := uniqueName(fm.FileName)
	wc, err := h.Create(r.Context(), saveName, fm.Size)
	if err != nil {
		emitErr(err.Error())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	limitedBody := io.LimitReader(r.Body, fm.Size+1)
	hasher := sha256.New()
	progReader := &progressReader{
		r:     io.TeeReader(limitedBody, hasher),
		total: fm.Size,
		onProgress: func(done, total int64) {
			s.broadcast(Event{
				Type: "transfer_progress",
				Data: map[string]any{
					"id":        transferID,
					"direction": "receive",
					"peer":      senderInfo.Alias,
					"file":      fm.FileName,
					"loaded":    done,
					"total":     total,
				},
			})
		},
	}
	written, copyErr := vfs.CopyBuffered(wc, progReader)
	closeErr := wc.Close()
	if copyErr != nil || closeErr != nil {
		_ = h.Remove(r.Context(), saveName, false)
		emitErr("upload failed")
		http.Error(w, "upload failed", http.StatusInternalServerError)
		return
	}

	// Reject bodies exceeding declared size to prevent unbounded disk exhaustion.
	if written > fm.Size {
		_ = h.Remove(r.Context(), saveName, false)
		emitErr("payload exceeds declared size")
		http.Error(w, "payload exceeds declared size", http.StatusRequestEntityTooLarge)
		return
	}

	// Verify optional SHA-256 digest; return 422 on mismatch
	if fm.SHA256 != "" {
		gotHex := hex.EncodeToString(hasher.Sum(nil))
		if !strings.EqualFold(gotHex, fm.SHA256) {
			_ = h.Remove(r.Context(), saveName, false)
			emitErr("sha256 mismatch")
			http.Error(w, "sha256 mismatch", http.StatusUnprocessableEntity)
			return
		}
	}

	fullStorePath := inboxSub + "/" + saveName
	s.mu.Lock()
	sess.savedPaths = append(sess.savedPaths, saveName)
	s.mu.Unlock()

	if s.shareSvc != nil {
		senderName := senderInfo.Alias
		if senderName == "" {
			senderName = senderIP
		}
		_, _ = s.shareSvc.AddInboxItem(r.Context(), share.InboxItem{
			Source:  "localsend",
			Sender:  senderName,
			Note:    fmt.Sprintf("LocalSend (%s)", senderInfo.DeviceModel),
			MountID: access.ManagedMountID,
			Path:    fullStorePath,
			Name:    fm.FileName,
			Size:    written,
			Mime:    vfs.GuessMime(fm.FileName),
		})
	}

	s.broadcast(Event{
		Type: "transfer_done",
		Data: map[string]any{
			"id":        transferID,
			"direction": "receive",
			"session":   sessionID,
			"file":      fm.FileName,
			"size":      written,
			"sender":    senderInfo.Alias,
		},
	})
	w.WriteHeader(http.StatusOK)
}

func (s *Service) handleCancel(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("sessionId")
	pendingChanged := false
	s.mu.Lock()
	if sess, ok := s.sessions[sessionID]; ok {
		sess.canceled = true
		delete(s.sessions, sessionID)
	}
	if pr, ok := s.pending[sessionID]; ok {
		select {
		case pr.decision <- false:
		default:
		}
		delete(s.pending, sessionID)
		pendingChanged = true
	}
	s.mu.Unlock()
	if pendingChanged {
		s.broadcast(Event{Type: "pending", Data: s.ListPending()})
	}
	w.WriteHeader(http.StatusOK)
}

// --- Web UI Controls: Accept/Reject, Peers, Manual Register, Send, SSE ---

func (s *Service) RespondRequest(id string, accept bool) bool {
	s.mu.Lock()
	pr, ok := s.pending[id]
	s.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case pr.decision <- accept:
		return true
	default:
		return false
	}
}

func (s *Service) ListPending() []*PendingRequest {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*PendingRequest, 0, len(s.pending))
	for _, pr := range s.pending {
		out = append(out, pr)
	}
	return out
}

func (s *Service) ListPeers() []Peer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Peer, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, *p)
	}
	return out
}

func (s *Service) validatePeerAddr(rawIP string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(rawIP))
	if err != nil || !addr.IsValid() || addr.Zone() != "" {
		return netip.Addr{}, errors.New("invalid peer IP address")
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() {
		return netip.Addr{}, errors.New("unspecified IP address not allowed")
	}
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return netip.Addr{}, errors.New("link-local IP address not allowed")
	}
	if addr.IsMulticast() {
		return netip.Addr{}, errors.New("multicast IP address not allowed")
	}
	if !s.allowLoopback && addr.IsLoopback() {
		return netip.Addr{}, errors.New("loopback IP address not allowed")
	}
	return addr, nil
}

func (s *Service) peerBaseURL(peer Peer) (string, error) {
	addr, err := s.validatePeerAddr(peer.IP)
	if err != nil {
		return "", err
	}
	proto := peer.Protocol
	if proto != "http" && proto != "https" {
		proto = "https"
	}
	port := peer.Port
	if port <= 0 || port > 65535 {
		port = 53317
	}
	return fmt.Sprintf("%s://%s", proto, net.JoinHostPort(addr.String(), strconv.Itoa(port))), nil
}

func (s *Service) upsertPeer(info DeviceInfo, ip string) {
	if info.Fingerprint == "" || info.Fingerprint == s.fingerprint {
		return
	}
	addr, err := s.validatePeerAddr(ip)
	if err != nil {
		return
	}
	port := info.Port
	if port <= 0 || port > 65535 {
		port = 53317
	}
	proto := info.Protocol
	if proto != "http" && proto != "https" {
		proto = "https"
	}
	s.mu.Lock()
	s.peers[info.Fingerprint] = &Peer{
		ID:          info.Fingerprint,
		Alias:       info.Alias,
		DeviceModel: info.DeviceModel,
		DeviceType:  info.DeviceType,
		IP:          addr.String(),
		Port:        port,
		Protocol:    proto,
		LastSeen:    time.Now().Unix(),
	}
	s.mu.Unlock()
	s.broadcast(Event{Type: "peers", Data: s.ListPeers()})
}

// RegisterPeer manually contacts a LocalSend device by IP:port (works across Docker bridge / AP isolation).
func (s *Service) RegisterPeer(ctx context.Context, ip string, port int) (*Peer, error) {
	addr, err := s.validatePeerAddr(ip)
	if err != nil {
		return nil, err
	}
	if port == 0 {
		port = 53317
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("invalid peer port")
	}
	hostPort := net.JoinHostPort(addr.String(), strconv.Itoa(port))
	body, _ := json.Marshal(s.deviceInfo(false))
	var lastErr error
	for _, proto := range []string{"https", "http"} {
		u := fmt.Sprintf("%s://%s/api/localsend/v2/register", proto, hostPort)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.discClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		var info DeviceInfo
		decErr := json.NewDecoder(resp.Body).Decode(&info)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK && decErr == nil && info.Fingerprint != "" {
			info.Port = port
			info.Protocol = proto
			s.upsertPeer(info, addr.String())
			s.mu.RLock()
			pPtr := s.peers[info.Fingerprint]
			s.mu.RUnlock()
			if pPtr != nil {
				peer := *pPtr
				return &peer, nil
			}
		}
		lastErr = fmt.Errorf("peer HTTP %d", resp.StatusCode)
	}
	return nil, lastErr
}

// SendFiles sends authorized mount files to a discovered peer using LocalSend v2.2 protocol.
func (s *Service) SendFiles(ctx context.Context, principal access.Principal, peerID, mountID string, paths []string, pin string) error {
	s.mu.RLock()
	peerPtr, ok := s.peers[peerID]
	var peer Peer
	if ok {
		peer = *peerPtr
	}
	s.mu.RUnlock()
	if !ok {
		return errors.New("peer not found")
	}
	baseURL, err := s.peerBaseURL(peer)
	if err != nil {
		return err
	}

	type sendFile struct {
		id     string
		rel    string
		handle *access.Handle
		meta   FileMeta
	}
	var list []sendFile
	filesMap := make(map[string]FileMeta, len(paths))

	for i, rawPath := range paths {
		h, rel, err := s.guard.ForUser(ctx, principal, mountID, rawPath, access.PermRead)
		if err != nil {
			return err
		}
		st, err := h.Stat(ctx, rel)
		if err != nil {
			return err
		}
		if st.IsDir {
			continue
		}
		fid := fmt.Sprintf("f%d", i+1)
		// Compute sha256 streaming so receiver can verify integrity
		rc, err := h.Open(ctx, rel)
		if err != nil {
			return err
		}
		hsh := sha256.New()
		_, copyErr := vfs.CopyBuffered(hsh, rc)
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		fm := FileMeta{
			ID:       fid,
			FileName: st.Name,
			Size:     st.Size,
			FileType: vfs.GuessMime(st.Name),
			SHA256:   hex.EncodeToString(hsh.Sum(nil)),
		}
		filesMap[fid] = fm
		list = append(list, sendFile{id: fid, rel: rel, handle: h, meta: fm})
	}
	if len(list) == 0 {
		return errors.New("no files selected")
	}

	// 1. Prepare-upload
	prepURL := baseURL + "/api/localsend/v2/prepare-upload"
	if pin != "" {
		prepURL += "?pin=" + url.QueryEscape(pin)
	}
	prepBody, _ := json.Marshal(PrepareUploadReq{
		Info:  s.deviceInfo(false),
		Files: filesMap,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, prepURL, bytes.NewReader(prepBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("peer rejected prepare-upload (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var prepResp PrepareUploadResp
	if err := json.NewDecoder(resp.Body).Decode(&prepResp); err != nil {
		return err
	}

	// 2. Parallel uploads (bounded concurrency = 3)
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	errCh := make(chan error, len(list))

	for _, sf := range list {
		tok, accepted := prepResp.Files[sf.id]
		if !accepted || tok == "" {
			continue
		}
		wg.Add(1)
		go func(item sendFile, fileTok string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			tid := prepResp.SessionID + ":" + item.id
			emitErr := func(err error) {
				s.broadcast(Event{
					Type: "transfer_error",
					Data: map[string]any{
						"id":        tid,
						"direction": "send",
						"peer":      peer.Alias,
						"file":      item.meta.FileName,
						"error":     err.Error(),
					},
				})
				errCh <- err
			}

			rc, err := item.handle.Open(ctx, item.rel)
			if err != nil {
				emitErr(err)
				return
			}
			defer rc.Close()

			progRc := &progressReader{
				r:     rc,
				total: item.meta.Size,
				onProgress: func(done, total int64) {
					s.broadcast(Event{
						Type: "transfer_progress",
						Data: map[string]any{
							"id":        tid,
							"direction": "send",
							"peer":      peer.Alias,
							"file":      item.meta.FileName,
							"loaded":    done,
							"total":     total,
						},
					})
				},
			}
			u := fmt.Sprintf("%s/api/localsend/v2/upload?sessionId=%s&fileId=%s&token=%s",
				baseURL, url.QueryEscape(prepResp.SessionID), url.QueryEscape(item.id), url.QueryEscape(fileTok))
			upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, progRc)
			if err != nil {
				emitErr(err)
				return
			}
			upReq.ContentLength = item.meta.Size
			upReq.Header.Set("Content-Type", "application/octet-stream")
			upResp, err := s.client.Do(upReq)
			if err != nil {
				emitErr(err)
				return
			}
			_ = upResp.Body.Close()
			if upResp.StatusCode != http.StatusOK {
				emitErr(fmt.Errorf("upload %s failed: HTTP %d", item.meta.FileName, upResp.StatusCode))
				return
			}
			s.broadcast(Event{
				Type: "transfer_done",
				Data: map[string]any{
					"id":        tid,
					"direction": "send",
					"peer":      peer.Alias,
					"file":      item.meta.FileName,
					"size":      item.meta.Size,
				},
			})
		}(sf, tok)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			return e
		}
	}
	return nil
}

// SendText sends a plain text snippet to a LocalSend peer using LocalSend v2 text preview transfer.
func (s *Service) SendText(ctx context.Context, peerID, text, pin string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("text cannot be empty")
	}
	s.mu.RLock()
	peerPtr, ok := s.peers[peerID]
	var peer Peer
	if ok {
		peer = *peerPtr
	}
	s.mu.RUnlock()
	if !ok {
		return errors.New("peer not found")
	}
	baseURL, err := s.peerBaseURL(peer)
	if err != nil {
		return err
	}
	fid := "txt1"
	prepBody, _ := json.Marshal(PrepareUploadReq{
		Info: s.deviceInfo(false),
		Files: map[string]FileMeta{
			fid: {
				ID:       fid,
				FileName: "message.txt",
				Size:     int64(len(text)),
				FileType: "text/plain",
				Preview:  text,
			},
		},
	})
	prepURL := baseURL + "/api/localsend/v2/prepare-upload"
	if pin != "" {
		prepURL += "?pin=" + url.QueryEscape(pin)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, prepURL, bytes.NewReader(prepBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		s.broadcast(Event{Type: "transfer_done", Data: map[string]any{"direction": "send", "peer": peer.Alias, "file": "文本消息", "size": len(text)}})
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("对方拒绝接收 (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var prepResp PrepareUploadResp
	if err := json.NewDecoder(resp.Body).Decode(&prepResp); err != nil {
		return fmt.Errorf("invalid prepare-upload response: %w", err)
	}
	if tok := prepResp.Files[fid]; tok != "" {
		u := fmt.Sprintf("%s/api/localsend/v2/upload?sessionId=%s&fileId=%s&token=%s",
			baseURL, url.QueryEscape(prepResp.SessionID), url.QueryEscape(fid), url.QueryEscape(tok))
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(text))
		if err != nil {
			return err
		}
		upReq.ContentLength = int64(len(text))
		upReq.Header.Set("Content-Type", "text/plain; charset=utf-8")
		upResp, err := s.client.Do(upReq)
		if err != nil {
			return err
		}
		_ = upResp.Body.Close()
		if upResp.StatusCode != http.StatusOK {
			return fmt.Errorf("发送文本失败: HTTP %d", upResp.StatusCode)
		}
	}
	s.broadcast(Event{Type: "transfer_done", Data: map[string]any{"direction": "send", "peer": peer.Alias, "file": "文本消息", "size": len(text)}})
	return nil
}

// DirectSendFile describes a temporary uploaded file from browser to forward straight to a LAN peer.
type DirectSendFile struct {
	Name    string
	TmpPath string
	Size    int64
	SHA256  string
}

// SendDirectFiles sends browser-uploaded local files straight to a LocalSend peer.
func (s *Service) SendDirectFiles(ctx context.Context, peerID, pin string, files []DirectSendFile) error {
	if len(files) == 0 {
		return errors.New("no files provided")
	}
	s.mu.RLock()
	peerPtr, ok := s.peers[peerID]
	var peer Peer
	if ok {
		peer = *peerPtr
	}
	s.mu.RUnlock()
	if !ok {
		return errors.New("peer not found")
	}
	baseURL, err := s.peerBaseURL(peer)
	if err != nil {
		return err
	}
	filesMap := make(map[string]FileMeta, len(files))
	for i, f := range files {
		fid := fmt.Sprintf("u%d", i+1)
		filesMap[fid] = FileMeta{
			ID:       fid,
			FileName: f.Name,
			Size:     f.Size,
			FileType: vfs.GuessMime(f.Name),
			SHA256:   f.SHA256,
		}
	}
	prepURL := baseURL + "/api/localsend/v2/prepare-upload"
	if pin != "" {
		prepURL += "?pin=" + url.QueryEscape(pin)
	}
	prepBody, _ := json.Marshal(PrepareUploadReq{Info: s.deviceInfo(false), Files: filesMap})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, prepURL, bytes.NewReader(prepBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("对方拒绝接收 (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var prepResp PrepareUploadResp
	if err := json.NewDecoder(resp.Body).Decode(&prepResp); err != nil {
		return err
	}
	for i, f := range files {
		fid := fmt.Sprintf("u%d", i+1)
		tok := prepResp.Files[fid]
		if tok == "" {
			continue
		}
		tid := prepResp.SessionID + ":" + fid
		emitErr := func(err error) error {
			s.broadcast(Event{
				Type: "transfer_error",
				Data: map[string]any{
					"id":        tid,
					"direction": "send",
					"peer":      peer.Alias,
					"file":      f.Name,
					"error":     err.Error(),
				},
			})
			return err
		}
		fh, err := os.Open(f.TmpPath)
		if err != nil {
			return emitErr(err)
		}
		pr := &progressReader{
			r:     fh,
			total: f.Size,
			onProgress: func(done, total int64) {
				s.broadcast(Event{
					Type: "transfer_progress",
					Data: map[string]any{
						"id":        tid,
						"direction": "send",
						"peer":      peer.Alias,
						"file":      f.Name,
						"loaded":    done,
						"total":     total,
					},
				})
			},
		}
		u := fmt.Sprintf("%s/api/localsend/v2/upload?sessionId=%s&fileId=%s&token=%s",
			baseURL, url.QueryEscape(prepResp.SessionID), url.QueryEscape(fid), url.QueryEscape(tok))
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, pr)
		if err != nil {
			_ = fh.Close()
			return emitErr(err)
		}
		upReq.ContentLength = f.Size
		upReq.Header.Set("Content-Type", "application/octet-stream")
		upResp, err := s.client.Do(upReq)
		_ = fh.Close()
		if err != nil {
			return emitErr(err)
		}
		_ = upResp.Body.Close()
		if upResp.StatusCode != http.StatusOK {
			return emitErr(fmt.Errorf("发送 %s 失败: HTTP %d", f.Name, upResp.StatusCode))
		}
		s.broadcast(Event{
			Type: "transfer_done",
			Data: map[string]any{"id": tid, "direction": "send", "peer": peer.Alias, "file": f.Name, "size": f.Size},
		})
	}
	return nil
}

func (s *Service) saveIncomingText(ctx context.Context, sender DeviceInfo, senderIP string, fm FileMeta) {
	st := s.Settings()
	inboxSub := strings.Trim(st.InboxDir, "/")
	if inboxSub == "" {
		inboxSub = "inbox/localsend"
	}
	h, err := s.guard.ForManaged(ctx, inboxSub, access.PermAll)
	if err != nil {
		return
	}
	saveName := uniqueName("text_message.txt")
	wc, err := h.Create(ctx, saveName, int64(len(fm.Preview)))
	if err != nil {
		return
	}
	_, _ = io.WriteString(wc, fm.Preview)
	_ = wc.Close()
	if s.shareSvc != nil {
		alias := sender.Alias
		if alias == "" {
			alias = senderIP
		}
		_, _ = s.shareSvc.AddInboxItem(ctx, share.InboxItem{
			Source:  "localsend",
			Sender:  alias,
			Note:    fm.Preview,
			MountID: access.ManagedMountID,
			Path:    inboxSub + "/" + saveName,
			Name:    "LocalSend文本.txt",
			Size:    int64(len(fm.Preview)),
			Mime:    "text/plain",
		})
	}
	s.broadcast(Event{
		Type: "transfer_done",
		Data: map[string]any{
			"direction": "receive",
			"file":      "文本消息",
			"size":      len(fm.Preview),
			"sender":    sender.Alias,
			"preview":   fm.Preview,
		},
	})
}

type progressReader struct {
	r          io.Reader
	total      int64
	loaded     int64
	lastEmit   time.Time
	onProgress func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.loaded += int64(n)
		if p.onProgress != nil && (time.Since(p.lastEmit) >= 180*time.Millisecond || err == io.EOF) {
			p.lastEmit = time.Now()
			p.onProgress(p.loaded, p.total)
		}
	}
	return n, err
}

// --- SSE Hub ---

func (s *Service) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	unsub := func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
	return ch, unsub
}

func (s *Service) broadcast(ev Event) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// --- Multicast Discovery (Multi-interface aware for Linux hosts with Docker bridges) ---

func (s *Service) broadcastMulticast(announce bool) {
	st := s.Settings()
	payload, _ := json.Marshal(s.deviceInfo(announce))
	dst, err := net.ResolveUDPAddr("udp4", fmt.Sprintf("%s:%d", MulticastGroup, st.Port))
	if err != nil {
		return
	}
	ifaces, _ := net.Interfaces()
	sentAny := false
	for i := range ifaces {
		ifi := &ifaces[i]
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(ifi.Name, "docker") || strings.HasPrefix(ifi.Name, "br-") || strings.HasPrefix(ifi.Name, "veth") {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		hasV4 := false
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() {
				continue
			}
			hasV4 = true
			break
		}
		if !hasV4 {
			continue
		}
		pc, err := net.ListenPacket("udp4", ":0")
		if err != nil {
			continue
		}
		p4 := ipv4.NewPacketConn(pc)
		if err := p4.SetMulticastInterface(ifi); err == nil {
			if _, err := p4.WriteTo(payload, nil, dst); err == nil {
				sentAny = true
			}
		}
		_ = pc.Close()
	}
	if !sentAny {
		if c, err := net.DialUDP("udp4", nil, dst); err == nil {
			_, _ = c.Write(payload)
			_ = c.Close()
		}
	}
}

func (s *Service) runMulticast(ctx context.Context) {
	st := s.Settings()
	groupIP := net.ParseIP(MulticastGroup)
	groupAddr := &net.UDPAddr{IP: groupIP, Port: st.Port}

	lc := net.ListenConfig{Control: reuseAddr}
	pc, err := lc.ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", st.Port))
	if err != nil {
		slog.Warn("localsend multicast listen unavailable (use manual IP in bridge/isolated networks)", "err", err)
		return
	}
	defer pc.Close()

	p4 := ipv4.NewPacketConn(pc)
	joined := 0
	if ifaces, err := net.Interfaces(); err == nil {
		for i := range ifaces {
			ifi := &ifaces[i]
			if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
				continue
			}
			if err := p4.JoinGroup(ifi, groupAddr); err == nil {
				joined++
			}
		}
	}
	if joined == 0 {
		if err := p4.JoinGroup(nil, groupAddr); err == nil {
			joined++
		}
	}
	_ = p4.SetMulticastLoopback(false)

	s.mu.Lock()
	s.multicastActive = joined > 0
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.multicastActive = false
		s.mu.Unlock()
	}()

	// Announce immediately and every 25s across all real LAN interfaces
	go func() {
		s.broadcastMulticast(true)
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.broadcastMulticast(true)
			}
		}
	}()

	buf := make([]byte, 8192)
	for {
		if ctx.Err() != nil {
			return
		}
		_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, src, err := pc.ReadFrom(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return
		}
		var info DeviceInfo
		if err := json.Unmarshal(buf[:n], &info); err != nil {
			continue
		}
		if info.Fingerprint == "" || info.Fingerprint == s.fingerprint {
			continue
		}
		srcIP := ""
		if uaddr, ok := src.(*net.UDPAddr); ok {
			srcIP = uaddr.IP.String()
		}
		if srcIP == "" {
			continue
		}
		s.upsertPeer(info, srcIP)
		if info.Announce {
			// Respond via HTTP register, falling back to multicast reply
			go func(pInfo DeviceInfo, ip string) {
				cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				if _, err := s.RegisterPeer(cctx, ip, pInfo.Port); err != nil {
					s.broadcastMulticast(false)
				}
			}(info, srcIP)
		}
	}
}

func (s *Service) prunePeersLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := time.Now()
			cutoff := now.Add(-2 * time.Minute).Unix()
			sessionCutoff := now.Add(-1 * time.Hour)
			s.mu.Lock()
			changed := false
			for id, p := range s.peers {
				if p.LastSeen < cutoff {
					delete(s.peers, id)
					changed = true
				}
			}
			for sid, sess := range s.sessions {
				if sess.createdAt.Before(sessionCutoff) {
					sess.canceled = true
					delete(s.sessions, sid)
				}
			}
			s.mu.Unlock()
			if changed {
				s.broadcast(Event{Type: "peers", Data: s.ListPeers()})
			}
		}
	}
}

// --- Helpers ---

// SanitizeFileName strictly reduces an incoming LocalSend filename to a safe basename.
func SanitizeFileName(raw string) string {
	replaced := strings.ReplaceAll(raw, `\`, "/")
	base := path.Base(replaced)
	base = strings.Map(func(r rune) rune {
		if r == 0 || r < 32 || r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, base)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return "file"
	}
	if _, err := vfs.CleanRel(base); err != nil {
		return "file_" + randHex(3)
	}
	return base
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func uniqueName(name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if len(ext) > 32 {
		ext = ""
		stem = name
	}
	maxStem := 248 - len(ext)
	if maxStem < 1 {
		maxStem = 1
	}
	stem = truncateUTF8Bytes(stem, maxStem)
	if stem == "" {
		stem = "file"
	}
	return fmt.Sprintf("%s_%s%s", stem, randHex(3), ext)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func loadOrCreateCert(dir string) (tls.Certificate, string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, "", err
	}
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")

	if _, err := os.Stat(certPath); errors.Is(err, os.ErrNotExist) {
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		tmpl := &x509.Certificate{
			SerialNumber: serial,
			Subject:      pkix.Name{CommonName: "Cubby LocalSend"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
			KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		keyDER, err := x509.MarshalECPrivateKey(priv)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
			return tls.Certificate{}, "", err
		}
		if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
			return tls.Certificate{}, "", err
		}
	}

	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if len(cert.Certificate) == 0 {
		return tls.Certificate{}, "", errors.New("empty certificate")
	}
	sum := sha256.Sum256(cert.Certificate[0])
	return cert, hex.EncodeToString(sum[:]), nil
}
