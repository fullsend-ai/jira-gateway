package grants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/fullsend-ai/jira-gateway/internal/audit"
	"github.com/fullsend-ai/jira-gateway/internal/config"
	"github.com/fullsend-ai/jira-gateway/internal/strictjson"
	"github.com/fullsend-ai/jira-gateway/internal/upstream"
)

// Fetch errors, mapped to fixed outcome words in the audit log.
var (
	// ErrFetchAuth: Atlassian refused the read client.
	ErrFetchAuth = errors.New("grants: the token endpoint refused the read client")
	// ErrFetchUpstream: the project search did not answer usefully
	// (transport error, timeout, 429, 5xx, a redirect, another status).
	ErrFetchUpstream = errors.New("grants: the project search did not answer")
	// ErrFetchBadPage: the search answered something unreadable.
	ErrFetchBadPage = errors.New("grants: the project search answered something unreadable")
)

// pageSize is the projects asked per search page. 50 ASCII properties
// at Jira's 32,768-character cap stay under the 3 MiB response cap.
// That margin is not a guarantee: multi-byte or heavily escaped values
// can take several bytes per character, and a page over the cap fails
// the whole fetch (closed), not just the project.
const pageSize = 50

// maxPages bounds the walk (50 projects per page, so 10,000 projects).
const maxPages = 200

// maxDetail clips a skip reason for the log. Reasons are fixed words plus
// the validated project key; no property value is ever part of one.
const maxDetail = 160

// maxEntrySkipLogs is how many malformed entries of one property are
// logged one by one in a fetch. Further ones are counted in
// Stats.Skipped and reported together in a single line.
const maxEntrySkipLogs = 5

// maxPropertyBytes caps one property value before it is parsed: Jira's own
// limit is 32,768 characters. A larger value skips its project. A whole
// search page over the response cap still fails the fetch.
const maxPropertyBytes = 32768

// Doer sends a GET upstream; *upstream.Forwarder satisfies it.
type Doer interface {
	Do(ctx context.Context, write bool, method, path, rawQuery string, body []byte) (*upstream.Result, error)
}

// Fetcher walks the Jira project search for the grant property.
type Fetcher struct {
	up          Doer
	cloudID     string
	propertyKey string
	log         *audit.Logger
}

// NewFetcher returns a Fetcher scanning cloudID's project search with
// the read OAuth client.
func NewFetcher(up Doer, cloudID, propertyKey string, log *audit.Logger) *Fetcher {
	return &Fetcher{up: up, cloudID: cloudID, propertyKey: propertyKey, log: log}
}

// Stats counts one fetch's outcome.
type Stats struct {
	Projects int // projects the search listed
	Grants   int // grants in the resulting table
	Skipped  int // grant entries skipped as malformed (a property that is not a map, or too large, counts as one)
}

// projectRow is one element of a search page's values: only the key and
// the requested property are read.
type projectRow struct {
	Key        string                     `json:"key"`
	Properties map[string]json.RawMessage `json:"properties"`
}

// searchPage is one project/search answer. The envelope is Jira
// response data (read with encoding/json, like every other Jira
// answer); each property value is security-relevant configuration and
// is parsed again, strictly, on its own.
type searchPage struct {
	IsLast bool         `json:"isLast"`
	Values []projectRow `json:"values"`
}

// Fetch walks every project the read client can browse, reads the grant
// property from each, and returns the grant table they define. A
// property value is a map from repository name to that repository's
// ids and level; each entry grants the carrying project to one
// repository identity (name, repository_id, repository_owner_id).
// Entries naming one identity merge across properties, and entries
// naming different identities coexist, so no project's property can
// displace another project's grant. A malformed entry is skipped and
// counted in Stats.Skipped — one entry's misconfiguration denies only
// that entry — and a property that is not a strict JSON map skips its
// project. A project without the property grants nothing and is not a
// skip.
func (f *Fetcher) Fetch(ctx context.Context) (*Store, Stats, error) {
	var stats Stats
	byID := map[config.Identity]*config.Grant{}
	startAt := 0
	for p := 0; ; p++ {
		if p >= maxPages {
			return nil, stats, fmt.Errorf("%w: more than %d pages", ErrFetchBadPage, maxPages)
		}
		q := url.Values{}
		q.Set("startAt", strconv.Itoa(startAt))
		q.Set("maxResults", strconv.Itoa(pageSize))
		// A stable order, so a project created mid-walk cannot shift a page.
		q.Set("orderBy", "key")
		q.Set("properties", f.propertyKey)
		res, err := f.up.Do(ctx, false, http.MethodGet,
			"/ex/jira/"+f.cloudID+"/rest/api/3/project/search", q.Encode(), nil)
		if err != nil {
			if errors.Is(err, upstream.ErrTokenRejected) {
				return nil, stats, ErrFetchAuth
			}
			return nil, stats, ErrFetchUpstream
		}
		if res.Status != http.StatusOK {
			return nil, stats, fmt.Errorf("%w: status %d", ErrFetchUpstream, res.Status)
		}
		var pg searchPage
		if err := json.Unmarshal(res.Body, &pg); err != nil {
			return nil, stats, ErrFetchBadPage
		}
		for _, row := range pg.Values {
			stats.Projects++
			f.fold(byID, row, &stats)
		}
		if pg.IsLast || len(pg.Values) == 0 {
			break
		}
		startAt += len(pg.Values)
	}
	gs := make([]*config.Grant, 0, len(byID))
	for _, g := range byID {
		gs = append(gs, g)
	}
	stats.Grants = len(gs)
	return NewStore(gs), stats, nil
}

// fold merges one search row into the table. The carrying project is
// the row's own key: a property can never grant another project. The
// property value is a map from repository name to that repository's
// ids and level; each entry is folded on its own, so a malformed entry
// skips only itself, and an empty map grants nothing.
func (f *Fetcher) fold(byID map[config.Identity]*config.Grant, row projectRow, stats *Stats) {
	skip := func(detail string) {
		stats.Skipped++
		if len(detail) > maxDetail {
			detail = detail[:maxDetail]
		}
		f.log.Event("WARNING", "grants_skip", detail)
	}
	if !config.ValidProjectKey(row.Key) {
		skip("project search returned a key that is not a project key")
		return
	}
	raw, ok := row.Properties[f.propertyKey]
	if !ok {
		return // no property: nothing to grant, not a skip
	}
	if len(raw) > maxPropertyBytes {
		skip("project " + row.Key + ": the property value is too large")
		return
	}
	obj, err := strictjson.ParseObject(raw)
	if err != nil {
		skip("project " + row.Key + ": the property is not a grant map")
		return
	}
	// A property can hold thousands of entries, and a project admin
	// writes it. Every malformed entry is counted, but only the first
	// maxEntrySkipLogs are logged one by one; the rest share one line,
	// so one property cannot flood the log on every refresh.
	entrySkips := 0
	skipEntry := func(detail string) {
		entrySkips++
		if entrySkips > maxEntrySkipLogs {
			stats.Skipped++
			return
		}
		skip(detail)
	}
	defer func() {
		if more := entrySkips - maxEntrySkipLogs; more > 0 {
			f.log.Event("WARNING", "grants_skip",
				"project "+row.Key+": "+strconv.Itoa(more)+" more malformed grant entries, not listed")
		}
	}()
	for name, v := range obj {
		// An entry holds exactly level, repository_id and
		// repository_owner_id: any other key set is refused.
		m, ok := v.(map[string]any)
		if !ok || len(m) != 3 {
			skipEntry("project " + row.Key + ": a grant entry is not a level, repository_id and repository_owner_id object")
			continue
		}
		repoID, _ := m["repository_id"].(string)
		ownerID, _ := m["repository_owner_id"].(string)
		level, _ := m["level"].(string)
		g, err := config.NewGrant(name, repoID, ownerID, f.cloudID, row.Key, level)
		if err != nil {
			// Fixed words only: the error quotes the property value.
			skipEntry("project " + row.Key + ": a grant entry's repository, ids or level are invalid")
			continue
		}
		// The table is keyed on the whole identity: an entry naming a
		// repository with other ids is another repository's grant, and
		// can neither displace nor join this one.
		id := g.Identity()
		if prev := byID[id]; prev != nil {
			if err := prev.AddProject(row.Key, level); err != nil {
				skipEntry("project " + row.Key + ": the project is listed twice at different levels")
			}
			continue
		}
		byID[id] = g
	}
}
