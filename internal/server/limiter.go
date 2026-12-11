package server

import (
	"errors"
	"net"
	"sync"
)

var (
	// ErrMaxConnections is returned when the global concurrent session limit is reached.
	ErrMaxConnections = errors.New("server is at maximum capacity")
	// ErrMaxConnsPerIP is returned when a single client IP exceeds its concurrent session limit.
	ErrMaxConnsPerIP = errors.New("too many concurrent connections from your IP")
)

// ConnLimiter enforces global and per-IP concurrent session limits.
type ConnLimiter struct {
	mu       sync.Mutex
	maxTotal int
	maxPerIP int
	total    int
	perIP    map[string]int
}

// NewConnLimiter constructs a ConnLimiter. Values <= 0 disable the corresponding limit.
func NewConnLimiter(maxTotal, maxPerIP int) *ConnLimiter {
	return &ConnLimiter{
		maxTotal: maxTotal,
		maxPerIP: maxPerIP,
		perIP:    make(map[string]int),
	}
}

// Acquire attempts to reserve a connection slot for remoteAddr.
// On success, the caller MUST invoke the returned release function when the session ends.
func (l *ConnLimiter) Acquire(remoteAddr string) (func(), error) {
	ip := extractIP(remoteAddr)

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.maxTotal > 0 && l.total >= l.maxTotal {
		return nil, ErrMaxConnections
	}
	if l.maxPerIP > 0 && l.perIP[ip] >= l.maxPerIP {
		return nil, ErrMaxConnsPerIP
	}

	l.total++
	l.perIP[ip]++

	var once sync.Once
	release := func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.total--
			if l.perIP[ip] <= 1 {
				delete(l.perIP, ip)
			} else {
				l.perIP[ip]--
			}
		})
	}
	return release, nil
}

// Counts returns current active total sessions and distinct client IPs.
func (l *ConnLimiter) Counts() (total int, uniqueIPs int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, len(l.perIP)
}

func extractIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}
