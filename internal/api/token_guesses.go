package api

import (
	"crypto/sha256"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

const (
	// tokenGuessLimit is how many different wrong operator tokens one client
	// may present in tokenGuessWindow.
	tokenGuessLimit  = 10
	tokenGuessWindow = 15 * time.Minute
	// tokenGuessPeerLimit is the same for a network peer whatever client it
	// says it forwards for: a program on this machine can write any
	// X-Forwarded-For, and a proxy's clients share one peer.
	tokenGuessPeerLimit = 100
	// tokenGuessMaxKeys bounds the map.
	tokenGuessMaxKeys = 10_000
)

// tokenGuessKey is who a wrong token is charged to.
type tokenGuessKey struct {
	peer bool
	addr string
}

func (k tokenGuessKey) limit() int {
	if k.peer {
		return tokenGuessPeerLimit
	}
	return tokenGuessLimit
}

// tokenGuessKeys are the client r came from and the peer that sent it.
func tokenGuessKeys(r *http.Request) []tokenGuessKey {
	peer := "unknown"
	if ip, ok := parseClientIP(r.RemoteAddr); ok {
		peer = ip.String()
	}
	return []tokenGuessKey{{addr: guessNetwork(clientAddress(r))}, {peer: true, addr: guessNetwork(peer)}}
}

// guessNetwork is the /64 of an IPv6 address, which one client holds whole,
// and any other address as it is.
func guessNetwork(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil || !ip.Is6() || ip.IsLoopback() {
		return addr
	}
	p, err := ip.Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

// tokenGuessLimiter counts the different wrong operator tokens each client
// presented lately. The same wrong token again is not another guess, so a
// browser or script that keeps presenting a replaced token stays at one. mu
// is a leaf lock.
type tokenGuessLimiter struct {
	mu      sync.Mutex
	guesses map[tokenGuessKey]map[[sha256.Size]byte]time.Time
}

func newTokenGuessLimiter() *tokenGuessLimiter {
	return &tokenGuessLimiter{guesses: make(map[tokenGuessKey]map[[sha256.Size]byte]time.Time)}
}

// blocked reports how long the client with keys must wait, zero when its
// next token is compared.
func (l *tokenGuessLimiter) blocked(keys []tokenGuessKey, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	var wait time.Duration
	for _, k := range keys {
		recent := l.recentLocked(k, now)
		if len(recent) < k.limit() {
			continue
		}
		oldest := now
		for _, at := range recent {
			if at.Before(oldest) {
				oldest = at
			}
		}
		wait = max(wait, oldest.Add(tokenGuessWindow).Sub(now))
	}
	return wait
}

// recentLocked drops what left the window and returns the rest of k's.
func (l *tokenGuessLimiter) recentLocked(k tokenGuessKey, now time.Time) map[[sha256.Size]byte]time.Time {
	recent := l.guesses[k]
	for sum, at := range recent {
		if now.Sub(at) >= tokenGuessWindow {
			delete(recent, sum)
		}
	}
	if len(recent) == 0 {
		delete(l.guesses, k)
		return nil
	}
	return recent
}

// failed charges a wrong token to every key.
func (l *tokenGuessLimiter) failed(keys []tokenGuessKey, token string, now time.Time) {
	sum := sha256.Sum256([]byte(token))
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range keys {
		recent := l.recentLocked(k, now)
		if recent == nil {
			if len(l.guesses) >= tokenGuessMaxKeys {
				// A stream of addresses must not grow the map forever.
				clear(l.guesses)
			}
			recent = make(map[[sha256.Size]byte]time.Time)
			l.guesses[k] = recent
		}
		if _, known := recent[sum]; !known {
			recent[sum] = now
		}
	}
}
