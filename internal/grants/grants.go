// Package grants holds the grant table the gateway authorizes against.
//
// A static table comes from the config file. A dynamic one is harvested
// from a Jira site's project entity properties, walking the project
// search: every project that carries the configured property grants
// its carrying project (never another one) to each repository the
// property names, at the level its entry names. The read OAuth client
// performs the walk, so the projects it can browse are exactly the
// projects whose properties can be harvested.
package grants

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fullsend-ai/jira-gateway/internal/audit"
	"github.com/fullsend-ai/jira-gateway/internal/config"
)

// fetchTimeout bounds one whole fetch, all pages.
const fetchTimeout = 60 * time.Second

// Store is one immutable grant table, keyed on the repository identity
// (name, repository_id, repository_owner_id).
type Store struct {
	byRepo map[config.Identity]*config.Grant
}

// NewStore returns a Store holding gs. Each grant must have its own
// identity.
func NewStore(gs []*config.Grant) *Store {
	s := &Store{byRepo: make(map[config.Identity]*config.Grant, len(gs))}
	for _, g := range gs {
		s.byRepo[g.Identity()] = g
	}
	return s
}

// Lookup returns the grant whose identity is exactly the token's
// (repository, repository_id, repository_owner_id), or nil.
func (s *Store) Lookup(repository, repositoryID, repositoryOwnerID string) *config.Grant {
	if s == nil {
		return nil
	}
	return s.byRepo[config.NewIdentity(repository, repositoryID, repositoryOwnerID)]
}

// Len returns the number of grants.
func (s *Store) Len() int {
	if s == nil {
		return 0
	}
	return len(s.byRepo)
}

// ErrStale means the table is older than its maximum age, so no grant in it
// is trusted (a revoked grant must not keep working while refreshes
// fail).
var ErrStale = errors.New("grants: the grant table is older than its maximum age")

// minMaxAge is the floor of MaxAge.
const minMaxAge = 3 * time.Minute

// MaxAge is how old the table may get before lookups refuse: three
// refresh intervals (two refreshes may fail), and at least 3 minutes.
func MaxAge(refresh time.Duration) time.Duration {
	if a := 3 * refresh; a > minMaxAge {
		return a
	}
	return minMaxAge
}

// Manager serves grant lookups from a table fetched from Jira and
// refreshed on a timer. A lookup only reads the current table: a miss
// never triggers a fetch, so new grants appear at the next refresh. A
// failed refresh keeps the last good table until it is MaxAge old; from
// then on every lookup refuses with ErrStale until a fetch succeeds.
// Only the startup fetch is fatal.
type Manager struct {
	fetch   *Fetcher
	log     *audit.Logger
	refresh time.Duration // periodic interval; 0 disables it (and the table goes stale)
	maxAge  time.Duration
	now     func() time.Time

	store atomic.Pointer[Store]
	// lastOK is m.now() at the last successful fetch, nil before the
	// first. Keeping the time.Time keeps its monotonic clock reading, so
	// a wall-clock step does not change the table's age.
	lastOK      atomic.Pointer[time.Time]
	staleLogged atomic.Bool // grants_stale was logged since the last successful fetch

	// The refresh loop is the only goroutine: Start adds it to wg before
	// it runs, and nothing else ever calls wg.Add. mu guards cancel and
	// stopped, which Start writes and Stop reads.
	mu      sync.Mutex
	cancel  context.CancelFunc
	stopped bool
	wg      sync.WaitGroup
}

// NewManager returns a Manager around fetch. refresh > 0 starts the
// periodic refresh in Start. With 0 there is no refresh, so the table
// goes stale MaxAge(0) after startup; the config refuses 0 in dynamic
// mode.
func NewManager(fetch *Fetcher, refresh time.Duration, log *audit.Logger) *Manager {
	return &Manager{fetch: fetch, log: log, refresh: refresh, maxAge: MaxAge(refresh), now: time.Now}
}

// WithClock replaces the clock the table's age is measured with (tests).
// Call it before Start.
func (m *Manager) WithClock(now func() time.Time) *Manager {
	m.now = now
	return m
}

// markFresh records a successful fetch.
func (m *Manager) markFresh() {
	now := m.now()
	m.lastOK.Store(&now)
	m.staleLogged.Store(false)
}

// stale reports whether the table is older than its maximum age, and
// logs grants_stale once per stale period. No successful fetch yet, or
// a negative age (a clock that went backwards), is stale too.
func (m *Manager) stale() bool {
	if last := m.lastOK.Load(); last != nil {
		if age := m.now().Sub(*last); age >= 0 && age <= m.maxAge {
			return false
		}
	}
	if m.staleLogged.CompareAndSwap(false, true) {
		m.log.Event("ERROR", "grants_stale",
			"the grant table is older than "+m.maxAge.String()+"; every lookup refuses until a fetch succeeds")
	}
	return true
}

// Start fetches the table once — the gateway must not serve without it
// (fail closed) — and starts the periodic refresh when refresh > 0.
// Stop ends it. The loop runs on the caller's context, not on the
// fetch's timeout.
func (m *Manager) Start(ctx context.Context) error {
	fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
	store, stats, err := m.fetch.Fetch(fetchCtx)
	cancel()
	if err != nil {
		return err
	}
	m.store.Store(store)
	m.markFresh()
	m.log.GrantsFetch("startup", "ok", stats.Projects, stats.Grants, stats.Skipped, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refresh > 0 && !m.stopped {
		loopCtx, cancel := context.WithCancel(ctx)
		m.cancel = cancel
		m.wg.Add(1)
		go m.loop(loopCtx)
	}
	return nil
}

// Stop ends the periodic refresh, cancelling a running refresh fetch,
// and waits for it to end.
// It may be called more than once, and before or during Start: a Start
// that finishes after Stop starts no refresh loop.
func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopped = true
	cancel := m.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

func (m *Manager) loop(ctx context.Context) {
	defer m.wg.Done()
	t := time.NewTicker(m.refresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.runFetch(ctx, "refresh")
		}
	}
}

// Lookup returns the grant for the token's exact identity from the
// current table, or nil, or ErrStale when the table is older than its
// maximum age. It never calls Jira.
func (m *Manager) Lookup(repository, repositoryID, repositoryOwnerID string) (*config.Grant, error) {
	if m.stale() {
		return nil, ErrStale
	}
	return m.store.Load().Lookup(repository, repositoryID, repositoryOwnerID), nil
}

// Len returns the number of grants in the current table.
func (m *Manager) Len() int { return m.store.Load().Len() }

// runFetch performs one fetch and installs the result on success. A
// failure keeps the last good table (until it is stale) and is logged,
// never returned: only the startup fetch (in Start) is fatal. A success
// that empties a table which had grants is logged as a warning. ctx is
// the refresh loop's context, so Stop cancels an in-flight fetch at once.
func (m *Manager) runFetch(ctx context.Context, reason string) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	store, stats, err := m.fetch.Fetch(ctx)
	if err != nil {
		outcome := "unavailable"
		switch {
		case errors.Is(err, ErrFetchAuth):
			outcome = "auth"
		case errors.Is(err, ErrFetchBadPage):
			outcome = "bad_response"
		}
		m.log.GrantsFetch(reason, outcome, stats.Projects, m.Len(), stats.Skipped, false)
		m.stale()
		return
	}
	prev := m.Len()
	m.store.Store(store)
	m.markFresh()
	m.log.GrantsFetch(reason, "ok", stats.Projects, stats.Grants, stats.Skipped, stats.Grants == 0 && prev > 0)
}
