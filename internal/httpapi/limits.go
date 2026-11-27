package httpapi

import (
	"sql-agent/internal/datasource"
	"sql-agent/internal/service"
	"sql-agent/internal/telemetry"
	"sync"
	"time"
)

type Options struct {
	Tracer                                                *telemetry.Tracer
	Connections                                           *datasource.Manager
	RoutingStore                                          *service.Store
	RequestsPerMinute, UserConcurrency, GlobalConcurrency int
	UsersFile, CatalogFile, DataSource                    string
	DatabaseName                                          string
	CookieSecure                                          bool
	ModelConfigured                                       bool
}
type allowance struct {
	Window       time.Time
	Used, Active int
}
type limiter struct {
	mu      sync.Mutex
	options Options
	users   map[string]*allowance
	active  int
	now     func() time.Time
}

func newLimiter(o Options) *limiter {
	if o.RequestsPerMinute <= 0 {
		o.RequestsPerMinute = 20
	}
	if o.UserConcurrency <= 0 {
		o.UserConcurrency = 2
	}
	if o.GlobalConcurrency <= 0 {
		o.GlobalConcurrency = 8
	}
	return &limiter{options: o, users: map[string]*allowance{}, now: time.Now}
}
func (l *limiter) acquire(subject string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	// Bound cardinality even when administrators rotate subjects over time.
	for key, u := range l.users {
		if u.Active == 0 && now.Sub(u.Window) >= time.Minute {
			delete(l.users, key)
		}
	}
	u := l.users[subject]
	if u == nil {
		if len(l.users) >= 1000 {
			return nil, false
		}
		u = &allowance{Window: now}
		l.users[subject] = u
	}
	if now.Sub(u.Window) >= time.Minute {
		u.Window = now
		u.Used = 0
	}
	if u.Used >= l.options.RequestsPerMinute || u.Active >= l.options.UserConcurrency || l.active >= l.options.GlobalConcurrency {
		return nil, false
	}
	u.Used++
	u.Active++
	l.active++
	var once sync.Once
	return func() { once.Do(func() { l.mu.Lock(); defer l.mu.Unlock(); u.Active--; l.active-- }) }, true
}
