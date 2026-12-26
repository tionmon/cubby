package webdrop

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fipot/cubby/internal/vfs"
)

const (
	// DefaultRoom is the shared LAN room name when no room code is supplied.
	DefaultRoom = "lan"
	// FileTTL is how long transient transfer files remain downloadable.
	FileTTL = 15 * time.Minute
	// MaxFileSize is the per-file size limit for WebDrop transfers (256 MiB).
	MaxFileSize int64 = 256 << 20
	// MaxFiles is the maximum number of concurrent transient files stored in the hub.
	MaxFiles = 100
	// MaxPeers is the maximum number of concurrent connected peers.
	MaxPeers = 64
	// MaxTextBytes is the maximum payload size for a text drop (64 KiB).
	MaxTextBytes = 64 << 10

	peerChanBuf      = 64
	unsubPeerTimeout = 2 * time.Minute

	EventInit  = "init"
	EventPeers = "peers"
	EventText  = "text"
	EventFile  = "file"
)

var (
	ErrInvalidRoom  = errors.New("webdrop: room must be 'lan' or 4-16 alphanumeric characters")
	ErrTooManyPeers = errors.New("webdrop: maximum concurrent peer limit reached")
	ErrTooManyFiles = errors.New("webdrop: maximum stored file limit reached")
	ErrUnauthorized = errors.New("webdrop: invalid peer credentials")
	ErrPeerNotFound = errors.New("webdrop: target peer not found")
	ErrRoomMismatch = errors.New("webdrop: target peer is in a different room")
	ErrEmptyText    = errors.New("webdrop: text payload is empty")
	ErrTextTooLarge = errors.New("webdrop: text payload exceeds 64 KiB limit")
	ErrFileTooLarge = errors.New("webdrop: file exceeds maximum allowed size")
	ErrHubClosed    = errors.New("webdrop: hub is closed")
)

// Peer represents a browser device currently present in a WebDrop room.
type Peer struct {
	ID         string `json:"id"`
	Alias      string `json:"alias"`
	DeviceType string `json:"device_type"`
	Room       string `json:"room"`
	IP         string `json:"ip"`
	JoinedAt   int64  `json:"joined_at"`
}

// InitPayload is sent as the initial "init" SSE event upon joining a room.
type InitPayload struct {
	Self   Peer   `json:"self"`
	Secret string `json:"secret"`
	Peers  []Peer `json:"peers"`
}

// TextPayload represents a text message pushed to peer(s) in a room.
type TextPayload struct {
	ID        string `json:"id"`
	FromID    string `json:"from_id"`
	FromAlias string `json:"from_alias"`
	Text      string `json:"text"`
	TS        int64  `json:"ts"`
}

// FileOffer announces a transient file available for download with a secret token.
type FileOffer struct {
	ID        string `json:"id"`
	FromID    string `json:"from_id"`
	FromAlias string `json:"from_alias"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Mime      string `json:"mime"`
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at"`
}

// Event is pushed over a peer's SSE event channel.
type Event struct {
	Type string `json:"type"` // init | peers | text | file
	Data any    `json:"data"`
}

type peerState struct {
	peer       Peer
	secret     string
	ch         chan Event
	subscribed bool
	closed     bool
	createdAt  time.Time
}

type fileEntry struct {
	offer     FileOffer
	path      string
	expiresAt time.Time
}

// Hub coordinates zero-install HTTP browser LAN transfers (peers, text drops, transient files).
type Hub struct {
	tempDir     string
	ownTempDir  bool
	fileTTL     time.Duration
	maxFileSize int64
	maxFiles    int
	maxPeers    int
	nowFn       func() time.Time

	mu     sync.RWMutex
	closed bool
	peers  map[string]*peerState
	files  map[string]*fileEntry
}

// New creates a WebDrop Hub storing transient transfer files under tempDir.
func New(tempDir string) *Hub {
	ownDir := false
	if strings.TrimSpace(tempDir) == "" {
		d, err := os.MkdirTemp("", "cubby-webdrop-*")
		if err == nil {
			tempDir = d
			ownDir = true
		} else {
			tempDir = filepath.Join(os.TempDir(), "cubby-webdrop")
			_ = os.MkdirAll(tempDir, 0o700)
		}
	} else {
		_ = os.MkdirAll(tempDir, 0o700)
	}
	return &Hub{
		tempDir:     tempDir,
		ownTempDir:  ownDir,
		fileTTL:     FileTTL,
		maxFileSize: MaxFileSize,
		maxFiles:    MaxFiles,
		maxPeers:    MaxPeers,
		nowFn:       time.Now,
		peers:       make(map[string]*peerState),
		files:       make(map[string]*fileEntry),
	}
}

func (h *Hub) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

// NormalizeRoom validates and normalizes a WebDrop room name.
// Empty or "lan" (case-insensitive) resolves to "lan"; otherwise requires 4-16 ASCII alphanumeric chars.
func NormalizeRoom(room string) (string, error) {
	r := strings.ToLower(strings.TrimSpace(room))
	if r == "" || r == DefaultRoom {
		return DefaultRoom, nil
	}
	if len(r) < 4 || len(r) > 16 {
		return "", ErrInvalidRoom
	}
	for i := 0; i < len(r); i++ {
		c := r[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'z'
		if !isDigit && !isLower {
			return "", ErrInvalidRoom
		}
	}
	return r, nil
}

// Join registers a peer and opens its SSE event channel in one atomic step.
// The returned channel receives an immediate "init" event containing {self, secret, peers}.
// Call leave() when the SSE connection closes to immediately remove the peer and notify the room.
func (h *Hub) Join(room, alias, deviceType, ip string) (*Peer, chan Event, func(), error) {
	normRoom, err := NormalizeRoom(room)
	if err != nil {
		return nil, nil, nil, err
	}

	now := h.now()
	peerID := randHex(8)
	secret := randHex(16)
	peer := Peer{
		ID:         peerID,
		Alias:      sanitizeAlias(alias, peerID),
		DeviceType: sanitizeDeviceType(deviceType),
		Room:       normRoom,
		IP:         strings.TrimSpace(ip),
		JoinedAt:   now.Unix(),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, nil, nil, ErrHubClosed
	}
	if len(h.peers) >= h.maxPeers {
		h.mu.Unlock()
		return nil, nil, nil, ErrTooManyPeers
	}

	ch := make(chan Event, peerChanBuf)
	ps := &peerState{
		peer:       peer,
		secret:     secret,
		ch:         ch,
		subscribed: true,
		createdAt:  now,
	}
	h.peers[peerID] = ps

	roomPeers := h.roomPeersLocked(normRoom)
	// Deliver init event directly to the joining peer.
	ch <- Event{
		Type: EventInit,
		Data: InitPayload{
			Self:   peer,
			Secret: secret,
			Peers:  roomPeers,
		},
	}
	// Notify all other subscribed peers in the same room.
	h.broadcastPeersLocked(normRoom, peerID, roomPeers)
	h.mu.Unlock()

	var once sync.Once
	leave := func() {
		once.Do(func() {
			h.removePeer(peerID)
		})
	}
	peerCopy := peer
	return &peerCopy, ch, leave, nil
}

// RegisterPeer pre-registers a peer and returns its metadata and authentication secret
// for two-step join + SSE subscribe flows. Call Subscribe with the returned ID and secret.
func (h *Hub) RegisterPeer(room, alias, deviceType, ip string) (*Peer, string, error) {
	normRoom, err := NormalizeRoom(room)
	if err != nil {
		return nil, "", err
	}

	now := h.now()
	peerID := randHex(8)
	secret := randHex(16)
	peer := Peer{
		ID:         peerID,
		Alias:      sanitizeAlias(alias, peerID),
		DeviceType: sanitizeDeviceType(deviceType),
		Room:       normRoom,
		IP:         strings.TrimSpace(ip),
		JoinedAt:   now.Unix(),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, "", ErrHubClosed
	}
	if len(h.peers) >= h.maxPeers {
		h.mu.Unlock()
		return nil, "", ErrTooManyPeers
	}
	h.peers[peerID] = &peerState{
		peer:       peer,
		secret:     secret,
		subscribed: false,
		createdAt:  now,
	}
	h.mu.Unlock()

	peerCopy := peer
	return &peerCopy, secret, nil
}

// Subscribe attaches an SSE event channel to a previously registered peer.
// Calling the returned leave() function removes the peer and broadcasts the updated room peer list.
func (h *Hub) Subscribe(peerID, secret string) (chan Event, func(), error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, nil, ErrHubClosed
	}
	ps, ok := h.peers[peerID]
	if !ok || !secretEqual(ps.secret, secret) {
		h.mu.Unlock()
		return nil, nil, ErrUnauthorized
	}

	// Replace any previous subscription channel cleanly.
	if ps.ch != nil && !ps.closed {
		ps.closed = true
		close(ps.ch)
	}
	ch := make(chan Event, peerChanBuf)
	ps.ch = ch
	ps.closed = false
	ps.subscribed = true

	room := ps.peer.Room
	roomPeers := h.roomPeersLocked(room)
	ch <- Event{
		Type: EventInit,
		Data: InitPayload{
			Self:   ps.peer,
			Secret: ps.secret,
			Peers:  roomPeers,
		},
	}
	h.broadcastPeersLocked(room, peerID, roomPeers)
	h.mu.Unlock()

	var once sync.Once
	leave := func() {
		once.Do(func() {
			h.removePeer(peerID)
		})
	}
	return ch, leave, nil
}

// ListPeers returns a snapshot of all connected peers in the given room.
func (h *Hub) ListPeers(room string) []Peer {
	normRoom, err := NormalizeRoom(room)
	if err != nil {
		return []Peer{}
	}
	h.mu.RLock()
	out := h.roomPeersLocked(normRoom)
	h.mu.RUnlock()
	return out
}

// SendText validates sender credentials and room membership, then pushes a "text" event
// to toPeerID (or all other peers in the sender's room when toPeerID is "" or "*").
func (h *Hub) SendText(fromID, secret, toPeerID, text string) error {
	if len(text) == 0 {
		return ErrEmptyText
	}
	if len(text) > MaxTextBytes {
		return ErrTextTooLarge
	}

	h.mu.RLock()
	defer h.mu.RUnlock()

	if h.closed {
		return ErrHubClosed
	}
	sender, ok := h.peers[fromID]
	if !ok || !secretEqual(sender.secret, secret) {
		return ErrUnauthorized
	}

	targets, err := h.resolveTargetsLocked(sender, toPeerID)
	if err != nil {
		return err
	}

	ev := Event{
		Type: EventText,
		Data: TextPayload{
			ID:        randHex(8),
			FromID:    sender.peer.ID,
			FromAlias: sender.peer.Alias,
			Text:      text,
			TS:        h.now().Unix(),
		},
	}
	for _, dst := range targets {
		trySend(dst, ev)
	}
	return nil
}

// UploadFile authenticates the sender, streams r to a transient temp file (capped at 256 MiB),
// generates a secret download token, and pushes a "file" offer event to target peer(s) in the same room.
func (h *Hub) UploadFile(fromID, secret, toPeerID, filename string, r io.Reader) (*FileOffer, error) {
	if r == nil {
		return nil, errors.New("webdrop: nil file reader")
	}

	// Pre-validate auth, room/target, and capacity before streaming file bytes.
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ErrHubClosed
	}
	sender, ok := h.peers[fromID]
	if !ok || !secretEqual(sender.secret, secret) {
		h.mu.Unlock()
		return nil, ErrUnauthorized
	}
	if _, err := h.resolveTargetsLocked(sender, toPeerID); err != nil {
		h.mu.Unlock()
		return nil, err
	}
	expiredPaths := h.pruneExpiredLocked(h.now())
	if len(h.files) >= h.maxFiles {
		h.mu.Unlock()
		removeFiles(expiredPaths)
		return nil, ErrTooManyFiles
	}
	senderAlias := sender.peer.Alias
	h.mu.Unlock()
	removeFiles(expiredPaths)

	cleanName := sanitizeDropFilename(filename)
	tmpFile, err := os.CreateTemp(h.tempDir, "drop-*.bin")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	// Stream while sniffing the first 512 bytes for MIME detection.
	var head bytes.Buffer
	limited := io.LimitReader(r, h.maxFileSize+1)
	bp := vfs.BufPool.Get().(*[]byte)
	buf := *bp
	defer vfs.BufPool.Put(bp)

	var written int64
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > h.maxFileSize {
				cleanupTmp()
				return nil, fmt.Errorf("%w: limit is %d bytes", ErrFileTooLarge, h.maxFileSize)
			}
			if head.Len() < 512 {
				need := 512 - head.Len()
				if n < need {
					need = n
				}
				_, _ = head.Write(buf[:need])
			}
			if _, werr := tmpFile.Write(buf[:n]); werr != nil {
				cleanupTmp()
				return nil, werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			cleanupTmp()
			return nil, rerr
		}
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}

	mimeType := detectDropMime(cleanName, head.Bytes())

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = os.Remove(tmpPath)
		return nil, ErrHubClosed
	}
	sender, ok = h.peers[fromID]
	if !ok || !secretEqual(sender.secret, secret) {
		h.mu.Unlock()
		_ = os.Remove(tmpPath)
		return nil, ErrUnauthorized
	}
	targets, err := h.resolveTargetsLocked(sender, toPeerID)
	if err != nil {
		h.mu.Unlock()
		_ = os.Remove(tmpPath)
		return nil, err
	}
	expiredPaths2 := h.pruneExpiredLocked(h.now())
	if len(h.files) >= h.maxFiles {
		h.mu.Unlock()
		_ = os.Remove(tmpPath)
		removeFiles(expiredPaths2)
		return nil, ErrTooManyFiles
	}

	now := h.now()
	exp := now.Add(h.fileTTL)
	offer := FileOffer{
		ID:        randHex(8),
		FromID:    fromID,
		FromAlias: senderAlias,
		Name:      cleanName,
		Size:      written,
		Mime:      mimeType,
		Token:     randHex(16),
		ExpiresAt: exp.Unix(),
	}
	h.files[offer.ID] = &fileEntry{
		offer:     offer,
		path:      tmpPath,
		expiresAt: exp,
	}

	ev := Event{Type: EventFile, Data: offer}
	for _, dst := range targets {
		trySend(dst, ev)
	}
	h.mu.Unlock()
	removeFiles(expiredPaths2)

	return &offer, nil
}

// OpenFile validates fileID, constant-time token, and expiry before returning
// the temp file path and metadata for serving downloads.
func (h *Hub) OpenFile(fileID, token string) (filePath string, name string, mime string, size int64, ok bool) {
	if fileID == "" || token == "" {
		return "", "", "", 0, false
	}
	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return "", "", "", 0, false
	}
	fe, exists := h.files[fileID]
	if !exists {
		h.mu.RUnlock()
		return "", "", "", 0, false
	}
	if !secretEqual(fe.offer.Token, token) || h.now().After(fe.expiresAt) {
		h.mu.RUnlock()
		return "", "", "", 0, false
	}
	filePath = fe.path
	name = fe.offer.Name
	mime = fe.offer.Mime
	size = fe.offer.Size
	h.mu.RUnlock()

	if _, err := os.Stat(filePath); err != nil {
		return "", "", "", 0, false
	}
	return filePath, name, mime, size, true
}

// PruneExpired deletes expired transient files, stale unsubscribed registrations,
// and orphaned drop-*.bin temp files older than FileTTL. Returns the number of removed items.
func (h *Hub) PruneExpired() int {
	now := h.now()

	h.mu.Lock()
	expiredPaths := h.pruneExpiredLocked(now)
	tracked := make(map[string]struct{}, len(h.files))
	for _, fe := range h.files {
		tracked[fe.path] = struct{}{}
	}
	// Reap stale unsubscribed RegisterPeer entries that never opened SSE.
	prunedPeers := 0
	for id, ps := range h.peers {
		if !ps.subscribed && now.Sub(ps.createdAt) > unsubPeerTimeout {
			delete(h.peers, id)
			prunedPeers++
		}
	}
	h.mu.Unlock()

	removed := prunedPeers
	for _, p := range expiredPaths {
		if err := os.Remove(p); err == nil || os.IsNotExist(err) {
			removed++
		}
	}

	// Sweep any orphaned drop-*.bin files left in tempDir from previous runs.
	if entries, err := os.ReadDir(h.tempDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasPrefix(e.Name(), "drop-") || !strings.HasSuffix(e.Name(), ".bin") {
				continue
			}
			full := filepath.Join(h.tempDir, e.Name())
			if _, ok := tracked[full]; ok {
				continue
			}
			info, ierr := e.Info()
			if ierr != nil {
				continue
			}
			if now.Sub(info.ModTime()) > h.fileTTL {
				if os.Remove(full) == nil {
					removed++
				}
			}
		}
	}
	return removed
}

// Close shuts down the hub, closes all active peer channels, and cleans transient files.
func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	for id, ps := range h.peers {
		if ps.ch != nil && !ps.closed {
			ps.closed = true
			close(ps.ch)
		}
		delete(h.peers, id)
	}
	paths := make([]string, 0, len(h.files))
	for id, fe := range h.files {
		paths = append(paths, fe.path)
		delete(h.files, id)
	}
	h.mu.Unlock()

	var errs []error
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	if h.ownTempDir {
		if err := os.RemoveAll(h.tempDir); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	} else if entries, err := os.ReadDir(h.tempDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "drop-") && strings.HasSuffix(e.Name(), ".bin") {
				if rerr := os.Remove(filepath.Join(h.tempDir, e.Name())); rerr != nil && !os.IsNotExist(rerr) {
					errs = append(errs, rerr)
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (h *Hub) removePeer(peerID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ps, ok := h.peers[peerID]
	if !ok {
		return
	}
	room := ps.peer.Room
	delete(h.peers, peerID)
	if ps.ch != nil && !ps.closed {
		ps.closed = true
		close(ps.ch)
	}
	if !h.closed {
		roomPeers := h.roomPeersLocked(room)
		h.broadcastPeersLocked(room, "", roomPeers)
	}
}

func (h *Hub) roomPeersLocked(room string) []Peer {
	out := make([]Peer, 0)
	for _, ps := range h.peers {
		if ps.peer.Room == room {
			out = append(out, ps.peer)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].JoinedAt != out[j].JoinedAt {
			return out[i].JoinedAt < out[j].JoinedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (h *Hub) broadcastPeersLocked(room, skipID string, peers []Peer) {
	for id, ps := range h.peers {
		if id == skipID || ps.peer.Room != room {
			continue
		}
		cloned := make([]Peer, len(peers))
		copy(cloned, peers)
		trySend(ps, Event{Type: EventPeers, Data: cloned})
	}
}

func (h *Hub) resolveTargetsLocked(sender *peerState, toPeerID string) ([]*peerState, error) {
	toPeerID = strings.TrimSpace(toPeerID)
	if toPeerID == "" || toPeerID == "*" {
		targets := make([]*peerState, 0)
		for id, ps := range h.peers {
			if id == sender.peer.ID || ps.peer.Room != sender.peer.Room {
				continue
			}
			targets = append(targets, ps)
		}
		return targets, nil
	}
	dst, ok := h.peers[toPeerID]
	if !ok {
		return nil, ErrPeerNotFound
	}
	if dst.peer.Room != sender.peer.Room {
		return nil, ErrRoomMismatch
	}
	return []*peerState{dst}, nil
}

func (h *Hub) pruneExpiredLocked(now time.Time) []string {
	var paths []string
	for id, fe := range h.files {
		if now.After(fe.expiresAt) {
			paths = append(paths, fe.path)
			delete(h.files, id)
		}
	}
	return paths
}

func trySend(ps *peerState, ev Event) {
	if ps.ch == nil || ps.closed {
		return
	}
	select {
	case ps.ch <- ev:
	default:
		// Slow/stalled consumer: never block hub mutex or other peers.
	}
}

func removeFiles(paths []string) {
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

func secretEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sanitizeAlias(alias, peerID string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(alias) {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 48 {
			break
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		suffix := peerID
		if len(suffix) > 4 {
			suffix = strings.ToUpper(suffix[:4])
		}
		return "Device-" + suffix
	}
	return out
}

func sanitizeDeviceType(dt string) string {
	s := strings.ToLower(strings.TrimSpace(dt))
	switch s {
	case "mobile", "phone", "ios", "android", "tablet", "desktop", "laptop", "web":
		return s
	case "":
		return "web"
	default:
		var b strings.Builder
		for _, r := range s {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				b.WriteRune(r)
				if b.Len() >= 24 {
					break
				}
			}
		}
		if b.Len() == 0 {
			return "web"
		}
		return b.String()
	}
}

func sanitizeDropFilename(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	s = path.Base(s)
	if s == "" || s == "." || s == "/" || s == ".." {
		return "file"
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
		return "file"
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
			return "file"
		}
	}
	return out
}

func detectDropMime(filename string, head []byte) string {
	extMime := vfs.GuessMime(filename)
	if extMime != "" && extMime != "application/octet-stream" {
		return extMime
	}
	if len(head) > 0 {
		sniff := http.DetectContentType(head)
		if semi := strings.IndexByte(sniff, ';'); semi >= 0 {
			sniff = strings.TrimSpace(sniff[:semi])
		}
		if sniff != "" {
			return sniff
		}
	}
	return "application/octet-stream"
}
