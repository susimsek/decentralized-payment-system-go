package controller

import (
	"context"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

// RateLimits are per process. Counts reset on restart and are not shared between replicas.
type RateLimits struct {
	TestPerSecond         int
	LivePerSecond         int
	TestGlobalPerSecond   int
	AuthFailuresPerMinute int
}

func DefaultRateLimits() RateLimits {
	return RateLimits{TestPerSecond: 25, LivePerSecond: 100, TestGlobalPerSecond: 500, AuthFailuresPerMinute: 20}
}

type rateWindow struct {
	count int
	until time.Time
}

type rateLimiter struct {
	mu         sync.Mutex
	limits     RateLimits
	now        func() time.Time
	accounts   map[tenancy.Scope]rateWindow
	failures   map[string]*failureBucket
	testGlobal rateWindow
}

const maxRateKeys = 10000

// sourceIPBucket groups IPv6 privacy addresses by /64 and normalizes mapped IPv4.
// Invalid or unavailable source addresses share a single fallback bucket.
func sourceIPBucket(ip string) string {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	address = address.Unmap().WithZone("")
	if address.IsUnspecified() {
		return ""
	}
	if address.Is4() {
		return address.String()
	}
	return netip.PrefixFrom(address, 64).Masked().String()
}

func newRateLimiter(limits RateLimits) *rateLimiter {
	return &rateLimiter{limits: limits, now: time.Now, accounts: make(map[tenancy.Scope]rateWindow), failures: make(map[string]*failureBucket)}
}

func (w rateWindow) current(now time.Time, duration time.Duration) rateWindow {
	if !now.Before(w.until) {
		return rateWindow{until: now.Add(duration)}
	}
	return w
}

func retrySeconds(until, now time.Time) int {
	return max(1, int(math.Ceil(until.Sub(now).Seconds())))
}

type failureBucket struct {
	tokens   float64
	updated  time.Time
	inFlight int
}

// authReservation remains attached to its bucket until the request finishes.
type authReservation struct {
	bucket   *failureBucket
	finished bool
}

type authAdmission struct {
	limiter       *rateLimiter
	reservation   *authReservation
	finished      bool
	shared        SharedAuthLimiter
	ctx           context.Context
	ip            string
	reservationID uuid.UUID
}

func (a *authAdmission) finish(failed bool) {
	if a == nil || a.finished {
		return
	}
	a.finished = true
	a.limiter.finishIP(a.reservation, failed)
	if a.shared != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), time.Second)
		defer cancel()
		_ = a.shared.FinishIP(ctx, a.ip, a.limiter.limits.AuthFailuresPerMinute, a.reservationID, failed)
	}
}

func (l *rateLimiter) refill(bucket *failureBucket, now time.Time) {
	elapsed := now.Sub(bucket.updated).Seconds()
	if elapsed > 0 {
		capacity := max(0, l.limits.AuthFailuresPerMinute-bucket.inFlight)
		bucket.tokens = min(float64(capacity), bucket.tokens+elapsed*float64(l.limits.AuthFailuresPerMinute)/60)
		bucket.updated = now
	}
}

func (l *rateLimiter) reserveIP(ip string) (*authReservation, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	bucket := l.failures[ip]
	if bucket == nil {
		if len(l.failures) >= maxRateKeys {
			for key, entry := range l.failures {
				l.refill(entry, now)
				if entry.inFlight == 0 && entry.tokens >= float64(l.limits.AuthFailuresPerMinute) {
					delete(l.failures, key)
				}
			}
			// Unknown IPs still pass through the bounded authentication gate.
			if len(l.failures) >= maxRateKeys {
				return nil, 0
			}
		}
		bucket = &failureBucket{tokens: float64(l.limits.AuthFailuresPerMinute), updated: now}
		l.failures[ip] = bucket
	}
	l.refill(bucket, now)
	if bucket.tokens < 1 {
		return nil, 1
	}
	bucket.tokens--
	bucket.inFlight++
	return &authReservation{bucket: bucket}, 0
}

func (l *rateLimiter) finishIP(reservation *authReservation, failed bool) {
	if reservation == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if reservation.finished {
		return
	}
	reservation.finished = true
	bucket := reservation.bucket
	l.refill(bucket, l.now())
	bucket.inFlight--
	if !failed {
		bucket.tokens = min(float64(l.limits.AuthFailuresPerMinute), bucket.tokens+1)
	}
}

func (l *rateLimiter) allowAccount(scope tenancy.Scope) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if _, exists := l.accounts[scope]; !exists && len(l.accounts) >= maxRateKeys {
		for key, window := range l.accounts {
			if !now.Before(window.until) {
				delete(l.accounts, key)
			}
		}
		if len(l.accounts) >= maxRateKeys {
			return 1
		}
	}
	window := l.accounts[scope].current(now, time.Second)
	limit := l.limits.TestPerSecond
	if scope.LiveMode {
		limit = l.limits.LivePerSecond
	}
	if window.count >= limit {
		return retrySeconds(window.until, now)
	}
	if !scope.LiveMode {
		global := l.testGlobal.current(now, time.Second)
		if global.count >= l.limits.TestGlobalPerSecond {
			return retrySeconds(global.until, now)
		}
		global.count++
		l.testGlobal = global
	}
	window.count++
	l.accounts[scope] = window
	return 0
}

func writeRateLimit(c fiber.Ctx, seconds int) error {
	c.Set("Retry-After", strconv.Itoa(seconds))
	problem := newProblem(http.StatusTooManyRequests, "")
	problem.Code = "RATE_LIMIT"
	return writeProblem(c, problem)
}
