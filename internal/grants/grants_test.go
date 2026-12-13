package grants

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fullsend-ai/jira-gateway/internal/audit"
	"github.com/fullsend-ai/jira-gateway/internal/config"
	"github.com/fullsend-ai/jira-gateway/internal/upstream"
)

const cloudID = "11111111-2222-3333-4444-555555555555"

// fakeProject is one project the fake Jira lists: key and the raw grant
// property ("" when the project has none).
type fakeProject struct {
	key, prop string
}

// fakeJira stands in for the project search: it paginates fakeProject
// like Jira's project search, and can be made to fail.
type fakeJira struct {
	mu       sync.Mutex
	calls    []string // raw query of each search call
	writes   int      // calls that asked for the write client
	fail     error    // when set, every call fails
	status   int      // when set, answered instead of a page
	body     string   // when set, answered instead of a page
	projects []fakeProject
	loop     bool // never mark isLast (a broken pagination)
}

func (f *fakeJira) Do(_ context.Context, write bool, _, _, rawQuery string, _ []byte) (*upstream.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, rawQuery)
	if write {
		f.writes++
	}
	if f.fail != nil {
		return nil, f.fail
	}
	if f.status != 0 {
		return &upstream.Result{Status: f.status}, nil
	}
	if f.body != "" {
		return &upstream.Result{Status: 200, Body: []byte(f.body)}, nil
	}
	q, _ := url.ParseQuery(rawQuery)
	startAt, _ := strconv.Atoi(q.Get("startAt"))
	maxResults, _ := strconv.Atoi(q.Get("maxResults"))
	propKey := q.Get("properties")
	// A broken pagination never marks isLast and keeps serving the same
	// page, so the walker's page bound is what stops it.
	if f.loop {
		startAt = 0
		maxResults = len(f.projects)
	}
	end := startAt + maxResults
	if end > len(f.projects) {
		end = len(f.projects)
	}
	var rows strings.Builder
	rows.WriteString(`{"isLast":`)
	if end >= len(f.projects) && !f.loop {
		rows.WriteString("true")
	} else {
		rows.WriteString("false")
	}
	rows.WriteString(`,"values":[`)
	for i := startAt; i < end; i++ {
		if i > startAt {
			rows.WriteString(",")
		}
		if f.projects[i].prop == "" {
			fmt.Fprintf(&rows, `{"key":%q}`, f.projects[i].key)
		} else {
			fmt.Fprintf(&rows, `{"key":%q,"properties":{%q:%s}}`, f.projects[i].key, propKey, f.projects[i].prop)
		}
	}
	rows.WriteString(`]}`)
	return &upstream.Result{Status: 200, Body: []byte(rows.String())}, nil
}

func (f *fakeJira) searchCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// entry is one grant entry in a property value: the repository name
// (the map key) and its ids and level (the map value).
type entry struct{ repo, id, owner, level string }

// prop builds a property value holding the entries, in the order given.
func prop(es ...entry) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, e := range es {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `%q:{"level":%q,"repository_id":%q,"repository_owner_id":%q}`, e.repo, e.level, e.id, e.owner)
	}
	b.WriteByte('}')
	return b.String()
}

// leadingZeroID is a repository id that fails only the leading-zero rule.
const leadingZeroID = "09876543210987654321"

func newFetcher[D Doer](f D) (*Fetcher, *bytes.Buffer) {
	var buf bytes.Buffer
	return NewFetcher(f, cloudID, "fullsend.gateway.grant", audit.New(&buf)), &buf
}

func TestFetchPaginationAndTable(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", prop(entry{"o/one", "1", "9", "read"})},
		{"DEF", ""},
		{"GHI", prop(entry{"o/one", "1", "9", "write"})},
		{"JKL", prop(entry{"o/two", "2", "9", "read"})},
	}}
	fetch, _ := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Projects != 4 || stats.Grants != 2 || stats.Skipped != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	one := store.Lookup("o/one", "1", "9")
	if one == nil || !one.HasProject("ABC") || !one.CanWrite("GHI") || one.CanWrite("ABC") {
		t.Fatalf("o/one = %+v", one)
	}
	if store.Lookup("o/two", "2", "9") == nil || store.Lookup("o/none", "3", "9") != nil {
		t.Fatalf("table = %+v", store)
	}
	// The read client was used, with the find-style query.
	if f.writes != 0 {
		t.Fatalf("fetch used the write client %d times", f.writes)
	}
	if got := f.calls[0]; got != "maxResults=50&orderBy=key&properties=fullsend.gateway.grant&startAt=0" {
		t.Fatalf("query = %q", got)
	}
	if store.Len() != 2 {
		t.Fatalf("store holds %d grants", store.Len())
	}
}

func TestFetchWalksPages(t *testing.T) {
	// The search returns at most 100 projects per page; simulate a walk
	// by answering pages of 2 through a wrapping fake.
	w := &wrapJira{page: 2, inner: fakeJira{projects: []fakeProject{
		{"ABC", prop(entry{"o/one", "1", "9", "read"})},
		{"DEF", prop(entry{"o/one", "1", "9", "write"})},
		{"GHI", prop(entry{"o/two", "2", "9", "read"})},
	}}}
	fetch, _ := newFetcher(w)
	store, _, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(w.seenStartAt) != 2 || w.seenStartAt[0] != 0 || w.seenStartAt[1] != 2 {
		t.Fatalf("startAt values = %v", w.seenStartAt)
	}
	if store.Len() != 2 {
		t.Fatalf("store = %d grants", store.Len())
	}
}

// wrapJira answers pages of two from three projects, recording the
// startAt of each call.
type wrapJira struct {
	page        int
	seenStartAt []int
	inner       fakeJira
}

func (w *wrapJira) Do(ctx context.Context, write bool, method, path, rawQuery string, body []byte) (*upstream.Result, error) {
	q, _ := url.ParseQuery(rawQuery)
	startAt, _ := strconv.Atoi(q.Get("startAt"))
	w.seenStartAt = append(w.seenStartAt, startAt)
	q.Set("maxResults", strconv.Itoa(w.page))
	return w.inner.Do(ctx, write, method, path, q.Encode(), body)
}

func TestFetchSkips(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", prop(entry{"o/one", "1", "9", "read"})},                                                     // good
		{"bad-key", prop(entry{"o/one", "1", "9", "read"})},                                                 // not a project key
		{"BCD", `"just a string"`},                                                                          // the property is not a map
		{"CDE", `{"repository":"o/x"}`},                                                                     // entry value not an object
		{"DEF", `{"o r":{"level":"read","repository_id":"2","repository_owner_id":"9"}}`},                   // entry key not owner/name
		{"EFG", prop(entry{"o/one", "3", "9", "read"})},                                                     // other ids: another repository, not a skip
		{"FGH", `{"o/dup":{"level":"read","repository_id":"1","repository_owner_id":"9","level":"write"}}`}, // duplicate key in an entry
		{"GHI", prop(entry{"o/two", "2", "9", "admin"})},                                                    // bad level
		{"HIJ", `{"o/three":{"level":"read","repository_id":5,"repository_owner_id":"9"}}`},                 // numeric id
		{"IJK", prop(entry{"o/four", leadingZeroID, "9", "read"})},                                          // leading-zero id
		{"KLM", `{"o/five":{"level":"read","repository_id":"2","repository_owner_id":"9","extra":1}}`},      // unknown entry key
		{"LMN", `{"o/dup":{"level":"read","repository_id":"1","repository_owner_id":"9"},"O/DUP":{"level":"write","repository_id":"1","repository_owner_id":"9"}}`}, // map keys differing only in case
	}}
	fetch, logBuf := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Skipped != 10 {
		t.Fatalf("skipped = %d, want 10 (stats %+v)", stats.Skipped, stats)
	}
	if g := store.Lookup("o/one", "1", "9"); g == nil || !g.HasProject("ABC") || g.HasProject("EFG") {
		t.Fatalf("the good entry was not served alone: %+v", g)
	}
	if g := store.Lookup("o/one", "3", "9"); g == nil || !g.HasProject("EFG") || g.HasProject("ABC") {
		t.Fatalf("o/one with other ids: %+v", g)
	}
	if store.Lookup("o r", "2", "9") != nil || store.Lookup("o/two", "2", "9") != nil || store.Lookup("o/three", "5", "9") != nil ||
		store.Lookup("o/dup", "1", "9") != nil || store.Lookup("o/four", leadingZeroID, "9") != nil || store.Lookup("o/five", "2", "9") != nil {
		t.Fatalf("bad entries granted: %+v", store)
	}
	// Each skip is logged with the project, and never a property value.
	logs := logBuf.String()
	if strings.Count(logs, "grants_skip") != 10 {
		t.Fatalf("skip logs = %d", strings.Count(logs, "grants_skip"))
	}
	for _, want := range []string{
		"project BCD: the property is not a grant map",
		"project FGH: the property is not a grant map",
		"project CDE: a grant entry is not a level, repository_id and repository_owner_id object",
		"project KLM: a grant entry is not a level, repository_id and repository_owner_id object",
		"project DEF: a grant entry's repository, ids or level are invalid",
		"project GHI: a grant entry's repository, ids or level are invalid",
		"project IJK: a grant entry's repository, ids or level are invalid",
		"project LMN: the property is not a grant map",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("no skip line %q: %s", want, logs)
		}
	}
	if strings.Contains(logs, "o/dup") || strings.Contains(logs, "o/four") {
		t.Fatalf("skip log detail: %s", logs)
	}
	// The invalid id is 20 digits, longer than any digit run in a log
	// timestamp or instance id, so it cannot match one by chance.
	if strings.Contains(logs, leadingZeroID) {
		t.Fatalf("skip log leaks the invalid id: %s", logs)
	}
}

// TestFetchMergesPerIdentity: properties naming the same identity (name,
// repository_id, repository_owner_id) merge; any other identity is a
// separate grant. No project's property displaces another project's.
func TestFetchMergesPerIdentity(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", prop(entry{"o/one", "1", "9", "read"})},
		{"DEF", prop(entry{"O/One", "1", "9", "write"})}, // same identity (name case aside), another project: merged
		{"JKL", prop(entry{"o/one", "2", "9", "write"})}, // same name, other repository_id: its own grant
		{"MNO", prop(entry{"o/two", "1", "9", "read"})},  // same repository_id, other name: its own grant
		{"PQR", prop(entry{"o/one", "1", "8", "read"})},  // other owner id: its own grant
	}}
	fetch, _ := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Skipped != 0 || stats.Grants != 4 {
		t.Fatalf("stats = %+v", stats)
	}
	one := store.Lookup("o/one", "1", "9")
	if one == nil || !one.HasProject("ABC") || !one.CanWrite("DEF") || one.CanWrite("ABC") || len(one.ProjectSet()) != 2 {
		t.Fatalf("o/one (1, 9) = %+v", one)
	}
	// Each other identity reaches only its own project.
	for _, c := range []struct{ repo, id, owner, project string }{
		{"o/one", "2", "9", "JKL"},
		{"o/two", "1", "9", "MNO"},
		{"o/one", "1", "8", "PQR"},
	} {
		g := store.Lookup(c.repo, c.id, c.owner)
		if g == nil || len(g.ProjectSet()) != 1 || !g.HasProject(c.project) {
			t.Errorf("%s (%s, %s) = %+v, want %s only", c.repo, c.id, c.owner, g, c.project)
		}
	}
	if store.Lookup("o/two", "2", "9") != nil {
		t.Fatal("a mixed identity matched")
	}
}

// TestFetchOrderDoesNotDisplace: whichever project the search lists
// first, both grants for one repository name load and each token gets
// only its own project.
func TestFetchOrderDoesNotDisplace(t *testing.T) {
	for _, order := range [][]fakeProject{
		{{"ABC", prop(entry{"o/one", "1", "9", "write"})}, {"DEF", prop(entry{"o/one", "2", "9", "write"})}},
		{{"DEF", prop(entry{"o/one", "2", "9", "write"})}, {"ABC", prop(entry{"o/one", "1", "9", "write"})}},
	} {
		fetch, _ := newFetcher(&fakeJira{projects: order})
		store, _, err := fetch.Fetch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		a, d := store.Lookup("o/one", "1", "9"), store.Lookup("o/one", "2", "9")
		if a == nil || d == nil || !a.CanWrite("ABC") || a.HasProject("DEF") || !d.CanWrite("DEF") || d.HasProject("ABC") {
			t.Fatalf("order %v: %+v / %+v", order, a, d)
		}
	}
}

// TestFetchMapGrantsSeveralRepositories: one property may grant its
// carrying project to several repositories, each at its own level, and
// another project's property may grant one of them again.
func TestFetchMapGrantsSeveralRepositories(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", prop(
			entry{"o/one", "1", "9", "read"},
			entry{"o/two", "2", "9", "write"},
		)},
		{"DEF", prop(entry{"o/one", "1", "9", "write"})},
	}}
	fetch, _ := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Projects != 2 || stats.Grants != 2 || stats.Skipped != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	one := store.Lookup("o/one", "1", "9")
	if one == nil || !one.HasProject("ABC") || !one.CanWrite("DEF") || one.CanWrite("ABC") || len(one.ProjectSet()) != 2 {
		t.Fatalf("o/one = %+v", one)
	}
	two := store.Lookup("o/two", "2", "9")
	if two == nil || !two.CanWrite("ABC") || len(two.ProjectSet()) != 1 {
		t.Fatalf("o/two = %+v", two)
	}
}

// TestMalformedEntrySkipsOnlyItself: a malformed entry denies only that
// entry; the property's other entries still grant, and only the
// malformed entry is counted and logged.
func TestMalformedEntrySkipsOnlyItself(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", `{"o/good":{"level":"read","repository_id":"1","repository_owner_id":"9"},` +
			`"o/bad":{"level":"admin","repository_id":"2","repository_owner_id":"9"},` +
			`"o/r":{"level":"read"}}`},
		{"DEF", prop(entry{"o/other", "3", "8", "read"})},
	}}
	fetch, logBuf := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Skipped != 2 || stats.Grants != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	if g := store.Lookup("o/good", "1", "9"); g == nil || !g.HasProject("ABC") {
		t.Fatalf("the good entry was held back by a bad one: %+v", g)
	}
	if store.Lookup("o/bad", "2", "9") != nil || store.Lookup("o/r", "", "9") != nil {
		t.Fatalf("a malformed entry granted: %+v", store)
	}
	if g := store.Lookup("o/other", "3", "8"); g == nil || !g.HasProject("DEF") {
		t.Fatalf("another project's grant was held back: %+v", g)
	}
	logs := logBuf.String()
	if strings.Count(logs, "grants_skip") != 2 || strings.Count(logs, "project ABC:") != 2 {
		t.Fatalf("skip logs: %s", logs)
	}
	if strings.Contains(logs, "o/good") || strings.Contains(logs, "o/bad") || strings.Contains(logs, "o/r") {
		t.Fatalf("skip log quotes a property value: %s", logs)
	}
}

// TestEmptyMapGrantsNothing: a property holding an empty map grants
// nothing and is not a skip, like a missing property.
func TestEmptyMapGrantsNothing(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", `{}`},
		{"DEF", prop(entry{"o/one", "1", "9", "read"})},
	}}
	fetch, logBuf := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Grants != 1 || stats.Skipped != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if store.Lookup("o/one", "1", "9") == nil || !store.Lookup("o/one", "1", "9").HasProject("DEF") {
		t.Fatalf("table = %+v", store)
	}
	if logs := logBuf.String(); strings.Contains(logs, "grants_skip") {
		t.Fatalf("an empty map was logged as a skip: %s", logs)
	}
}

// TestOldFormatPropertyFailsClosed: a property in the previous
// single-grant shape (repository, repository_id, repository_owner_id,
// level as top-level keys) is not a grant map; each of its four fields
// is a malformed entry, so the property grants nothing.
func TestOldFormatPropertyFailsClosed(t *testing.T) {
	f := &fakeJira{projects: []fakeProject{
		{"ABC", `{"repository":"o/old","repository_id":"1","repository_owner_id":"9","level":"read"}`},
	}}
	fetch, logBuf := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Grants != 0 || stats.Skipped != 4 {
		t.Fatalf("stats = %+v", stats)
	}
	if store.Lookup("o/old", "1", "9") != nil || store.Lookup("repository", "o/old", "9") != nil {
		t.Fatalf("an old-format property granted: %+v", store)
	}
	if logs := logBuf.String(); strings.Count(logs, "grants_skip") != 4 {
		t.Fatalf("skip logs: %s", logs)
	}
}

// TestManyMalformedEntriesLogOnce: every malformed entry is counted,
// but one property logs at most maxEntrySkipLogs of them one by one
// and a single line for the rest, and its valid entry still loads.
func TestManyMalformedEntriesLogOnce(t *testing.T) {
	const bad = 40
	var b strings.Builder
	b.WriteString(`{"o/good":{"level":"read","repository_id":"1","repository_owner_id":"9"}`)
	for i := range bad {
		fmt.Fprintf(&b, `,"o/bad%d":1`, i)
	}
	b.WriteString(`}`)
	f := &fakeJira{projects: []fakeProject{{"ABC", b.String()}, {"DEF", `{"o/bad":1}`}}}
	fetch, logBuf := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Grants != 1 || stats.Skipped != bad+1 {
		t.Fatalf("stats = %+v", stats)
	}
	if g := store.Lookup("o/good", "1", "9"); g == nil || !g.HasProject("ABC") {
		t.Fatalf("the valid entry did not load: %+v", store)
	}
	logs := logBuf.String()
	// ABC: maxEntrySkipLogs lines and one summary. DEF: its own line;
	// the cap is per property.
	if n := strings.Count(logs, "grants_skip"); n != maxEntrySkipLogs+2 {
		t.Fatalf("skip logs = %d: %s", n, logs)
	}
	want := fmt.Sprintf("project ABC: %d more malformed grant entries, not listed", bad-maxEntrySkipLogs)
	if strings.Count(logs, want) != 1 {
		t.Fatalf("no summary line %q in: %s", want, logs)
	}
	if strings.Count(logs, "project DEF:") != 1 {
		t.Fatalf("DEF's skip was not logged on its own: %s", logs)
	}
}

func TestFetchErrors(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(*fakeJira)
		match error
	}{
		"transport":  {func(f *fakeJira) { f.fail = errors.New("boom") }, ErrFetchUpstream},
		"auth":       {func(f *fakeJira) { f.fail = upstream.ErrTokenRejected }, ErrFetchAuth},
		"status 403": {func(f *fakeJira) { f.status = 403 }, ErrFetchUpstream},
		"status 429": {func(f *fakeJira) { f.status = 429 }, ErrFetchUpstream},
		"status 500": {func(f *fakeJira) { f.status = 500 }, ErrFetchUpstream},
		"bad page":   {func(f *fakeJira) { f.body = `not json` }, ErrFetchBadPage},
		"endless": {func(f *fakeJira) {
			f.loop = true
			f.projects = []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}
		}, ErrFetchBadPage},
	} {
		f := &fakeJira{}
		c.setup(f)
		fetch, _ := newFetcher(f)
		if _, _, err := fetch.Fetch(context.Background()); !errors.Is(err, c.match) {
			t.Errorf("%s: err = %v, want %v", name, err, c.match)
		}
	}
}

func TestManagerStartFailClosed(t *testing.T) {
	f := &fakeJira{fail: errors.New("jira down")}
	fetch, _ := newFetcher(f)
	m := NewManager(fetch, 0, audit.New(io.Discard))
	if err := m.Start(context.Background()); err == nil {
		t.Fatal("startup fetch failure was not fatal")
	}
	if m.Len() != 0 {
		t.Fatal("a failed startup left grants installed")
	}
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition never held")
}

func TestManagerServesAndRefreshes(t *testing.T) {
	var buf bytes.Buffer
	log := audit.New(&buf)
	f := &fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}
	fetch := NewFetcher(f, cloudID, "fullsend.gateway.grant", log)
	m := NewManager(fetch, 10*time.Millisecond, log)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	if lookup(t, m, "o/one", "1", "9") == nil {
		t.Fatal("startup grants not served")
	}
	// A hit triggers no fetch.
	before := f.searchCalls()
	lookup(t, m, "o/one", "1", "9")
	if f.searchCalls() != before {
		t.Fatal("a hit fetched")
	}
	// A refresh failure keeps the last good table.
	f.mu.Lock()
	calls := len(f.calls)
	f.fail = errors.New("jira down")
	f.mu.Unlock()
	waitFor(t, func() bool { return f.searchCalls() > calls })
	if lookup(t, m, "o/one", "1", "9") == nil {
		t.Fatal("failed refresh dropped the table")
	}
	// Once Jira answers again, the next refresh picks the change up.
	f.mu.Lock()
	f.fail = nil
	f.projects = []fakeProject{{"DEF", prop(entry{"o/one", "1", "9", "write"})}}
	f.mu.Unlock()
	waitFor(t, func() bool { g := lookup(t, m, "o/one", "1", "9"); return g != nil && g.CanWrite("DEF") })
	if g := lookup(t, m, "o/one", "1", "9"); g == nil || !g.CanWrite("DEF") || g.HasProject("ABC") {
		t.Fatalf("refresh did not replace the table: %+v", g)
	}
	// After Stop the log is stable: the failure was logged, never a
	// property value.
	m.Stop()
	logs := buf.String()
	if !strings.Contains(logs, `"trigger":"startup"`) || !strings.Contains(logs, `"outcome":"unavailable"`) {
		t.Fatalf("grants_fetch log: %s", logs)
	}
	if strings.Contains(logs, "o/one") {
		t.Fatalf("grants_fetch log carries a property value: %s", logs)
	}
}

// TestManagerMissNeverFetches: a lookup miss answers nil at once from the
// current table and fetches nothing, even when Jira now holds a grant
// for that repository; the next refresh picks it up.
func TestManagerMissNeverFetches(t *testing.T) {
	var buf bytes.Buffer
	log := audit.New(&buf)
	f := &fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}
	m := NewManager(NewFetcher(f, cloudID, "fullsend.gateway.grant", log), time.Hour, log)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	f.mu.Lock()
	f.projects = []fakeProject{{"ABC", prop(entry{"o/new", "2", "9", "write"})}}
	f.mu.Unlock()
	if g := lookup(t, m, "o/new", "2", "9"); g != nil {
		t.Fatalf("a miss was answered from Jira: %+v", g)
	}
	if n := f.searchCalls(); n != 1 {
		t.Fatalf("search calls = %d, want 1 (startup only)", n)
	}
	m.runFetch(context.Background(), "refresh")
	if g := lookup(t, m, "o/new", "2", "9"); g == nil || !g.CanWrite("ABC") {
		t.Fatalf("refresh did not pick the new grant up: %+v", g)
	}
	if strings.Contains(buf.String(), `"trigger":"miss"`) {
		t.Fatal("a miss-triggered fetch was logged")
	}
}

// TestManagerConcurrentMissesFetchNothing: many concurrent misses return
// at once and make no upstream call.
func TestManagerConcurrentMissesFetchNothing(t *testing.T) {
	log := audit.New(io.Discard)
	// slow would hold every miss for 100 ms per page if a miss fetched.
	slow := &slowJira{fakeJira: fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}, delay: 100 * time.Millisecond}
	m := NewManager(NewFetcher(slow, cloudID, "fullsend.gateway.grant", log), time.Hour, log)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lookup(t, m, "o/none", "7", "9")
		}()
	}
	wg.Wait()
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("misses took %v", d)
	}
	if n := slow.searchCalls(); n != 1 {
		t.Fatalf("search calls = %d, want 1 (startup only)", n)
	}
}

type slowJira struct {
	fakeJira
	delay time.Duration
}

func (s *slowJira) Do(ctx context.Context, write bool, method, path, rawQuery string, body []byte) (*upstream.Result, error) {
	time.Sleep(s.delay)
	return s.fakeJira.Do(ctx, write, method, path, rawQuery, body)
}

// lookup is Manager.Lookup for a table that must be fresh.
func lookup(t *testing.T, m *Manager, repo, id, owner string) *config.Grant {
	t.Helper()
	g, err := m.Lookup(repo, id, owner)
	if err != nil {
		t.Errorf("lookup %s: %v", repo, err)
		return nil
	}
	return g
}

// clock is a settable time source.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestMaxAge(t *testing.T) {
	for _, c := range []struct{ refresh, want time.Duration }{
		{0, 3 * time.Minute},
		{30 * time.Second, 3 * time.Minute},
		{time.Minute, 3 * time.Minute},
		{5 * time.Minute, 15 * time.Minute},
		{time.Hour, 3 * time.Hour},
	} {
		if got := MaxAge(c.refresh); got != c.want {
			t.Errorf("MaxAge(%v) = %v, want %v", c.refresh, got, c.want)
		}
	}
}

// TestManagerStaleRefuses: once the last successful fetch is older than
// the maximum age, every lookup refuses (hits included) and one
// grants_stale event is logged; the next successful fetch serves again.
func TestManagerStaleRefuses(t *testing.T) {
	var buf bytes.Buffer
	log := audit.New(&buf)
	f := &fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}
	clk := &clock{now: time.Unix(1_800_000_000, 0)}
	m := NewManager(NewFetcher(f, cloudID, "fullsend.gateway.grant", log), 10*time.Minute, log).WithClock(clk.Now)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	clk.Add(30*time.Minute - time.Second)
	if lookup(t, m, "o/one", "1", "9") == nil {
		t.Fatal("fresh table refused")
	}
	// Refreshes fail from here on: the table keeps its age.
	f.mu.Lock()
	f.fail = errors.New("jira down")
	f.mu.Unlock()
	m.runFetch(context.Background(), "refresh")
	clk.Add(2 * time.Second)
	for i := 0; i < 3; i++ {
		if g, err := m.Lookup("o/one", "1", "9"); g != nil || !errors.Is(err, ErrStale) {
			t.Fatalf("stale lookup = %+v, %v", g, err)
		}
	}
	if g, err := m.Lookup("o/none", "7", "9"); g != nil || !errors.Is(err, ErrStale) {
		t.Fatalf("stale miss = %+v, %v", g, err)
	}
	if n := strings.Count(buf.String(), `"message":"grants_stale"`); n != 1 {
		t.Fatalf("grants_stale events = %d, want 1: %s", n, buf.String())
	}
	// A successful fetch makes the table fresh again.
	f.mu.Lock()
	f.fail = nil
	f.mu.Unlock()
	m.runFetch(context.Background(), "refresh")
	if lookup(t, m, "o/one", "1", "9") == nil {
		t.Fatal("refreshed table refused")
	}
	// Going stale again logs again.
	clk.Add(31 * time.Minute)
	if _, err := m.Lookup("o/one", "1", "9"); !errors.Is(err, ErrStale) {
		t.Fatalf("second stale lookup: %v", err)
	}
	if n := strings.Count(buf.String(), `"message":"grants_stale"`); n != 2 {
		t.Fatalf("grants_stale events = %d, want 2", n)
	}
}

// TestManagerStaleNoticedByRefresh: a failed refresh that finds the
// table past its maximum age logs grants_stale without waiting for a
// lookup.
func TestManagerStaleNoticedByRefresh(t *testing.T) {
	var buf bytes.Buffer
	log := audit.New(&buf)
	f := &fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}
	clk := &clock{now: time.Unix(1_800_000_000, 0)}
	m := NewManager(NewFetcher(f, cloudID, "fullsend.gateway.grant", log), time.Minute, log).WithClock(clk.Now)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	f.mu.Lock()
	f.fail = errors.New("jira down")
	f.mu.Unlock()
	clk.Add(3*time.Minute + time.Second)
	m.runFetch(context.Background(), "refresh")
	if !strings.Contains(buf.String(), `"message":"grants_stale"`) {
		t.Fatalf("no grants_stale event: %s", buf.String())
	}
}

// TestManagerEmptiedFetchWarns: a successful fetch that returns no grant
// while the previous table had some is logged as a warning.
func TestManagerEmptiedFetchWarns(t *testing.T) {
	var buf bytes.Buffer
	log := audit.New(&buf)
	f := &fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}
	m := NewManager(NewFetcher(f, cloudID, "fullsend.gateway.grant", log), time.Hour, log)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	f.mu.Lock()
	f.projects = []fakeProject{{"ABC", ""}}
	f.mu.Unlock()
	m.runFetch(context.Background(), "refresh")
	m.runFetch(context.Background(), "refresh") // empty to empty: no warning
	var sev []string
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.Contains(l, `"message":"grants_fetch"`) {
			var v struct{ Severity, Outcome string }
			if err := json.Unmarshal([]byte(l), &v); err != nil {
				t.Fatal(err)
			}
			sev = append(sev, v.Severity+"/"+v.Outcome)
		}
	}
	if fmt.Sprint(sev) != "[INFO/ok WARNING/ok INFO/ok]" {
		t.Fatalf("grants_fetch severities = %v", sev)
	}
}

// TestSkipLogNeverQuotesAProperty: a skip names the project and a fixed
// reason, never any part of the property value.
func TestSkipLogNeverQuotesAProperty(t *testing.T) {
	const marker = "PLANTEDMARKER"
	f := &fakeJira{projects: []fakeProject{
		{"ABC", prop(entry{"o/" + marker + " x", "1", "9", "read"})}, // bad repository name (map key)
		{"BCD", prop(entry{"o/r", "1" + marker, "9", "read"})},       // bad repository_id
		{"CDE", prop(entry{"o/r", "1", marker, "read"})},             // bad repository_owner_id
		{"DEF", prop(entry{"o/r", "1", "9", marker})},                // bad level
		{"EFG", `{"` + marker + `":1}`},                              // entry value not an object
	}}
	fetch, logBuf := newFetcher(f)
	_, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Skipped != 5 {
		t.Fatalf("skipped = %d", stats.Skipped)
	}
	logs := logBuf.String()
	if strings.Contains(logs, marker) || strings.Contains(logs, "o/r") {
		t.Fatalf("skip log quotes a property value: %s", logs)
	}
	for _, p := range []string{"ABC", "BCD", "CDE", "DEF", "EFG"} {
		if !strings.Contains(logs, "project "+p+":") {
			t.Errorf("no skip line for %s: %s", p, logs)
		}
	}
}

// TestOversizedPropertySkipsItsProject: a property value over Jira's
// 32,768-character cap skips its project with a fixed reason; the rest
// of the page still loads.
func TestOversizedPropertySkipsItsProject(t *testing.T) {
	big := `{"o/big":{"level":"read","repository_id":"2","repository_owner_id":"9","pad":"` +
		strings.Repeat("x", maxPropertyBytes) + `"}}`
	f := &fakeJira{projects: []fakeProject{
		{"ABC", prop(entry{"o/one", "1", "9", "read"})},
		{"BIG", big},
	}}
	fetch, logBuf := newFetcher(f)
	store, stats, err := fetch.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Skipped != 1 || store.Lookup("o/one", "1", "9") == nil {
		t.Fatalf("stats %+v", stats)
	}
	if !strings.Contains(logBuf.String(), "project BIG: the property value is too large") {
		t.Fatalf("skip log: %s", logBuf.String())
	}
	if maxPropertyBytes != 32768 {
		t.Fatalf("maxPropertyBytes = %d", maxPropertyBytes)
	}
}

// TestManagerStopRacesStart: Stop may run while Start is still fetching,
// twice, or before Start; it never races Start's setup, and a Stop that
// came first keeps the refresh loop from starting.
func TestManagerStopRacesStart(t *testing.T) {
	log := audit.New(io.Discard)
	slow := &slowJira{fakeJira: fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}, delay: 20 * time.Millisecond}
	m := NewManager(NewFetcher(slow, cloudID, "fullsend.gateway.grant", log), 10*time.Millisecond, log)
	m.Stop() // before Start
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.Start(context.Background())
	}()
	m.Stop()
	<-done
	m.Stop()
	calls := slow.searchCalls()
	time.Sleep(60 * time.Millisecond)
	if n := slow.searchCalls(); n != calls {
		t.Fatalf("refresh loop ran after Stop: %d more searches", n-calls)
	}
}

// TestManagerClockBackwardsIsStale: a clock that reads earlier than the
// last successful fetch gives a negative age, which is stale, not fresh.
func TestManagerClockBackwardsIsStale(t *testing.T) {
	log := audit.New(io.Discard)
	f := &fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}
	clk := &clock{now: time.Unix(1_800_000_000, 0)}
	m := NewManager(NewFetcher(f, cloudID, "fullsend.gateway.grant", log), 10*time.Minute, log).WithClock(clk.Now)
	if g, err := m.Lookup("o/one", "1", "9"); g != nil || !errors.Is(err, ErrStale) {
		t.Fatalf("lookup before any fetch = %+v, %v", g, err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	if lookup(t, m, "o/one", "1", "9") == nil {
		t.Fatal("fresh table refused")
	}
	clk.Add(-time.Second)
	if g, err := m.Lookup("o/one", "1", "9"); g != nil || !errors.Is(err, ErrStale) {
		t.Fatalf("lookup with the clock moved backwards = %+v, %v", g, err)
	}
}

// hangingJira answers the first search (the startup fetch), then blocks
// every later one until its context ends.
type hangingJira struct {
	fakeJira
	n       atomic.Int32
	once    sync.Once
	blocked chan struct{}
}

func (h *hangingJira) Do(ctx context.Context, write bool, method, path, rawQuery string, body []byte) (*upstream.Result, error) {
	if h.n.Add(1) > 1 {
		h.once.Do(func() { close(h.blocked) })
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.fakeJira.Do(ctx, write, method, path, rawQuery, body)
}

// TestManagerStopCancelsRefresh: Stop cancels an in-flight refresh at
// once instead of waiting out the fetch timeout.
func TestManagerStopCancelsRefresh(t *testing.T) {
	log := audit.New(io.Discard)
	h := &hangingJira{fakeJira: fakeJira{projects: []fakeProject{{"ABC", prop(entry{"o/one", "1", "9", "read"})}}}, blocked: make(chan struct{})}
	m := NewManager(NewFetcher(h, cloudID, "fullsend.gateway.grant", log), 10*time.Millisecond, log)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("no refresh reached the upstream")
	}
	done := make(chan struct{})
	start := time.Now()
	go func() {
		m.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Stop is still waiting on the hanging refresh after 1s")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("Stop took %v", d)
	}
}
