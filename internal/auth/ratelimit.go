package auth

import (
	"container/list"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

type ipBucket struct {
	ip          string
	limiter     *rate.Limiter
	fails       []time.Time
	bannedUntil time.Time
}

// IPRateLimiter enforces per-IP bounded LRU rate limits, a global limit, and temporary bans on consecutive failures.
type IPRateLimiter struct {
	mu          sync.Mutex
	maxIPs      int
	perIPRate   rate.Limit
	perIPBurst  int
	global      *rate.Limiter
	failWindow  time.Duration
	failMax     int
	banDuration time.Duration
	items       map[string]*list.Element
	lru         *list.List
	nowFn       func() time.Time
}

func NewIPRateLimiter(perIP rate.Limit, burst int, globalRate rate.Limit, globalBurst int) *IPRateLimiter {
	return &IPRateLimiter{
		maxIPs:      4096,
		perIPRate:   perIP,
		perIPBurst:  burst,
		global:      rate.NewLimiter(globalRate, globalBurst),
		failWindow:  10 * time.Minute,
		failMax:     10,
		banDuration: time.Hour,
		items:       make(map[string]*list.Element, 64),
		lru:         list.New(),
		nowFn:       time.Now,
	}
}

func (l *IPRateLimiter) getOrCreateLocked(ip string) *ipBucket {
	if el, ok := l.items[ip]; ok {
		l.lru.MoveToFront(el)
		return el.Value.(*ipBucket)
	}
	if l.lru.Len() >= l.maxIPs {
		oldest := l.lru.Back()
		if oldest != nil {
			b := oldest.Value.(*ipBucket)
			delete(l.items, b.ip)
			l.lru.Remove(oldest)
		}
	}
	b := &ipBucket{
		ip:      ip,
		limiter: rate.NewLimiter(l.perIPRate, l.perIPBurst),
	}
	el := l.lru.PushFront(b)
	l.items[ip] = el
	return b
}

// Allow checks ban status, per-IP token bucket, and global limit.
func (l *IPRateLimiter) Allow(ip string) (allowed bool, banned bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	b := l.getOrCreateLocked(ip)
	if now.Before(b.bannedUntil) {
		return false, true
	}
	if !b.limiter.AllowN(now, 1) {
		return false, false
	}
	if !l.global.AllowN(now, 1) {
		return false, false
	}
	return true, false
}

// RecordFailure records a failed attempt (e.g., bad pickup code / wrong password) and bans after failMax within failWindow.
func (l *IPRateLimiter) RecordFailure(ip string) (bannedNow bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	b := l.getOrCreateLocked(ip)
	cutoff := now.Add(-l.failWindow)
	kept := b.fails[:0]
	for _, ts := range b.fails {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	b.fails = kept
	if len(b.fails) >= l.failMax {
		b.bannedUntil = now.Add(l.banDuration)
		b.fails = nil
		return true
	}
	return false
}

// RecordSuccess clears consecutive failures for an IP.
func (l *IPRateLimiter) RecordSuccess(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.items[ip]; ok {
		b := el.Value.(*ipBucket)
		b.fails = nil
	}
}

// ClientIP extracts the client IP from RemoteAddr (or X-Real-IP / rightmost valid
// non-loopback IP in X-Forwarded-For when behind a localhost reverse proxy).
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if parsed := net.ParseIP(xri); parsed != nil && !parsed.IsLoopback() {
				return parsed.String()
			}
		}
		xffVals := r.Header.Values("X-Forwarded-For")
		for i := len(xffVals) - 1; i >= 0; i-- {
			parts := strings.Split(xffVals[i], ",")
			for j := len(parts) - 1; j >= 0; j-- {
				cand := strings.TrimSpace(parts[j])
				if cand == "" {
					continue
				}
				if parsed := net.ParseIP(cand); parsed != nil && !parsed.IsLoopback() {
					return parsed.String()
				}
			}
		}
	}
	return host
}
