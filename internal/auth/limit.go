package auth

import (
	"sync"
	"time"
)

type attemptWindow struct {
	started time.Time
	count   int
}

type attemptLimiter struct {
	mu      sync.Mutex
	sources map[string]attemptWindow
	global  attemptWindow
}

// AllowAttempt limits costly unauthenticated requests. Proxy headers are not
// keys: the HTTP layer passes only the actual TCP peer's normalized address.
func (s *Service) AllowAttempt(source string) (bool, int) {
	l := &s.limiter
	l.mu.Lock()
	defer l.mu.Unlock()
	now := s.now()
	if l.sources == nil {
		l.sources = make(map[string]attemptWindow)
	}
	for key, window := range l.sources {
		if now.Sub(window.started) >= time.Minute {
			delete(l.sources, key)
		}
	}
	if l.global.started.IsZero() || now.Sub(l.global.started) >= time.Minute {
		l.global = attemptWindow{started: now}
	}
	window, exists := l.sources[source]
	if !exists {
		window.started = now
	}
	if l.global.count >= 60 || window.count >= 5 || !exists && len(l.sources) >= 1024 {
		return false, 60
	}
	window.count++
	l.global.count++
	l.sources[source] = window
	return true, 0
}
