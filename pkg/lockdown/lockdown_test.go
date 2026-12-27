package lockdown

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/githubv4mock"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/muesli/cache2go"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/require"
)

const (
	testOwner = "octo-org"
	testRepo  = "octo-repo"
	testUser  = "octocat"
)

type viewerLoginQuery struct {
	Viewer struct {
		Login githubv4.String
	}
}

type repoAccessQuery struct {
	Viewer struct {
		Login githubv4.String
	}
	Repository struct {
		IsPrivate githubv4.Boolean
	} `graphql:"repository(owner: $owner, name: $name)"`
}

type countingTransport struct {
	mu    sync.Mutex
	next  http.RoundTripper
	calls int
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.next.RoundTrip(req)
}

func (c *countingTransport) CallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func newMockGQLClient(viewerLogin string, isPrivate bool) (*githubv4.Client, *countingTransport) {
	variables := map[string]any{
		"owner": githubv4.String(testOwner),
		"name":  githubv4.String(testRepo),
	}

	httpClient := githubv4mock.NewMockedHTTPClient(
		githubv4mock.NewQueryMatcher(
			viewerLoginQuery{},
			nil,
			githubv4mock.DataResponse(map[string]any{
				"viewer": map[string]any{"login": viewerLogin},
			}),
		),
		githubv4mock.NewQueryMatcher(
			repoAccessQuery{},
			variables,
			githubv4mock.DataResponse(map[string]any{
				"viewer":     map[string]any{"login": viewerLogin},
				"repository": map[string]any{"isPrivate": isPrivate},
			}),
		),
	)
	counting := &countingTransport{next: httpClient.Transport}
	httpClient.Transport = counting
	gqlClient := githubv4.NewClient(httpClient)
	return gqlClient, counting
}

func newMockRESTServer(t *testing.T, permission string) *gogithub.Client {
	t.Helper()
	restServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := gogithub.RepositoryPermissionLevel{Permission: new(permission)}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(restServer.Close)
	restClient, err := gogithub.NewClient(gogithub.WithEnterpriseURLs(restServer.URL+"/", restServer.URL+"/"))
	require.NoError(t, err)
	return restClient
}

func newMockRepoAccessCache(t *testing.T, ttl time.Duration) (*RepoAccessCache, *countingTransport) {
	t.Helper()
	gqlClient, counting := newMockGQLClient(testUser, false)
	restClient := newMockRESTServer(t, "write")
	cache := NewRepoAccessCache(
		gqlClient,
		restClient,
		WithTTL(ttl),
		WithCacheName(t.Name()),
	)
	return cache, counting
}

func TestRepoAccessCacheEvictsAfterTTL(t *testing.T) {
	ctx := t.Context()

	cache, transport := newMockRepoAccessCache(t, 5*time.Millisecond)
	info, err := cache.getRepoAccessInfo(ctx, testUser, testOwner, testRepo)
	require.NoError(t, err)
	require.False(t, info.IsPrivate)
	require.True(t, info.HasPushAccess)
	require.EqualValues(t, 1, transport.CallCount())

	time.Sleep(20 * time.Millisecond)

	info, err = cache.getRepoAccessInfo(ctx, testUser, testOwner, testRepo)
	require.NoError(t, err)
	require.False(t, info.IsPrivate)
	require.True(t, info.HasPushAccess)
	require.EqualValues(t, 2, transport.CallCount())
}

func TestRepoAccessCacheIsolatesViewerPerInstance(t *testing.T) {
	ctx := t.Context()

	cacheName := t.Name()
	restClient := newMockRESTServer(t, "read")

	attackerGQL, _ := newMockGQLClient("attacker", false)
	attackerCache := NewRepoAccessCache(attackerGQL, restClient, WithCacheName(cacheName))
	safe, err := attackerCache.IsSafeContent(ctx, "attacker", testOwner, testRepo)
	require.NoError(t, err)
	require.True(t, safe)

	victimGQL, _ := newMockGQLClient("victim", false)
	victimCache := NewRepoAccessCache(victimGQL, restClient, WithCacheName(cacheName))
	safe, err = victimCache.IsSafeContent(ctx, "attacker", testOwner, testRepo)
	require.NoError(t, err)
	require.False(t, safe, "attacker-authored content must not be safe for the victim")

	safe, err = victimCache.IsSafeContent(ctx, "victim", testOwner, testRepo)
	require.NoError(t, err)
	require.True(t, safe)
}

func TestRepoAccessCacheIdentityScopedKeys(t *testing.T) {
	restClient := newMockRESTServer(t, "write")
	gqlClient, _ := newMockGQLClient(testUser, false)

	newCache := func(opts ...RepoAccessOption) *RepoAccessCache {
		return NewRepoAccessCache(gqlClient, restClient, opts...)
	}

	unscoped := newCache().cacheKey(testOwner, testRepo)
	alice := newCache(WithIdentity("token-alice")).cacheKey(testOwner, testRepo)
	aliceAgain := newCache(WithIdentity("token-alice")).cacheKey(testOwner, testRepo)
	bob := newCache(WithIdentity("token-bob")).cacheKey(testOwner, testRepo)

	require.Equal(t, alice, aliceAgain, "the same identity must map to the same key so it keeps a warm cache")
	require.NotEqual(t, alice, bob, "different identities must map to different keys")
	require.NotEqual(t, alice, unscoped, "a scoped identity must not collide with unscoped entries")
	require.NotContains(t, alice, "token-alice", "the raw identity must never appear in a cache key")

	require.Equal(t, unscoped, newCache(WithIdentity("")).cacheKey(testOwner, testRepo),
		"an empty identity must leave entries unscoped")
	require.Equal(t, alice, newCache(WithIdentity("token-alice")).cacheKey(strings.ToUpper(testOwner), strings.ToUpper(testRepo)),
		"identity scoping must preserve owner/repo case-insensitivity")
}

// Regression test for #3107: a table per identity leaks, so isolation must come
// from the entry key inside one table.
func TestRepoAccessCacheIdentityScopingIsolatesWithinOneTable(t *testing.T) {
	ctx := t.Context()

	restClient := newMockRESTServer(t, "write")
	table := cache2go.Cache(t.Name())
	t.Cleanup(table.Flush)

	newCache := func(gqlClient *githubv4.Client, identity string) *RepoAccessCache {
		return NewRepoAccessCache(gqlClient, restClient, WithCacheName(t.Name()), WithIdentity(identity))
	}

	aliceGQL, aliceTransport := newMockGQLClient("alice", true)
	_, err := newCache(aliceGQL, "token-alice").getRepoAccessInfo(ctx, testUser, testOwner, testRepo)
	require.NoError(t, err)
	require.EqualValues(t, 1, aliceTransport.CallCount())

	bobGQL, bobTransport := newMockGQLClient("bob", true)
	_, err = newCache(bobGQL, "token-bob").getRepoAccessInfo(ctx, testUser, testOwner, testRepo)
	require.NoError(t, err)
	require.EqualValues(t, 1, bobTransport.CallCount(),
		"a different identity must fetch its own trust decision, not reuse another identity's cached entry")

	require.EqualValues(t, 2, table.Count(),
		"per-identity entries must be stored in one shared table rather than a table per identity")

	_, err = newCache(aliceGQL, "token-alice").getRepoAccessInfo(ctx, testUser, testOwner, testRepo)
	require.NoError(t, err)
	require.EqualValues(t, 1, aliceTransport.CallCount(), "repeated requests from the same identity should reuse the warm cache")
	require.EqualValues(t, 2, table.Count(), "a repeated request from a known identity must not add another entry")
}

// Key-scoped entries stay bounded because ordinary idle-TTL cleanup reclaims
// them; a table per identity could not shrink this way.
func TestRepoAccessCacheIdentityScopedEntriesAreReclaimed(t *testing.T) {
	ctx := t.Context()

	restClient := newMockRESTServer(t, "write")
	table := cache2go.Cache(t.Name())
	t.Cleanup(table.Flush)

	identities := []string{"token-a", "token-b", "token-c"}
	for _, identity := range identities {
		gqlClient, _ := newMockGQLClient(testUser, false)
		cache := NewRepoAccessCache(gqlClient, restClient,
			WithCacheName(t.Name()),
			WithIdentity(identity),
			WithTTL(500*time.Millisecond),
		)
		_, err := cache.getRepoAccessInfo(ctx, testUser, testOwner, testRepo)
		require.NoError(t, err)
	}

	require.EqualValues(t, len(identities), table.Count(), "each identity should hold exactly one entry in the shared table")

	require.Eventually(t, func() bool { return table.Count() == 0 }, 30*time.Second, 10*time.Millisecond,
		"per-identity entries must be reclaimed by ordinary idle-TTL cleanup so cache storage stays bounded")
}

type flakyTransport struct {
	mu    sync.Mutex
	failN int
	calls int
	next  http.RoundTripper
}

func (f *flakyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls++
	shouldFail := f.calls <= f.failN
	f.mu.Unlock()
	if shouldFail {
		return nil, errors.New("simulated transient failure")
	}
	return f.next.RoundTrip(req)
}

func TestRepoAccessCacheRetriesViewerLoginAfterTransientError(t *testing.T) {
	ctx := t.Context()

	httpClient := githubv4mock.NewMockedHTTPClient(
		githubv4mock.NewQueryMatcher(
			viewerLoginQuery{},
			nil,
			githubv4mock.DataResponse(map[string]any{
				"viewer": map[string]any{"login": testUser},
			}),
		),
	)
	flaky := &flakyTransport{next: httpClient.Transport, failN: 1}
	httpClient.Transport = flaky
	gqlClient := githubv4.NewClient(httpClient)

	cache := NewRepoAccessCache(gqlClient, nil, WithCacheName(t.Name()))

	_, err := cache.viewerLoginFor(ctx)
	require.Error(t, err, "first call should surface the transient failure")

	login, err := cache.viewerLoginFor(ctx)
	require.NoError(t, err, "second call must retry, not return the cached error")
	require.Equal(t, testUser, login)
}

func TestRepoAccessCacheRejectsEmptyViewerLogin(t *testing.T) {
	ctx := t.Context()

	httpClient := githubv4mock.NewMockedHTTPClient(
		githubv4mock.NewQueryMatcher(
			viewerLoginQuery{},
			nil,
			githubv4mock.DataResponse(map[string]any{
				"viewer": map[string]any{"login": ""},
			}),
		),
	)
	gqlClient := githubv4.NewClient(httpClient)

	cache := NewRepoAccessCache(gqlClient, nil, WithCacheName(t.Name()))

	_, err := cache.viewerLoginFor(ctx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "empty")
}

func TestRepoAccessCacheNonPositiveTTLDisablesCaching(t *testing.T) {
	for _, tc := range []struct {
		name string
		ttl  time.Duration
	}{
		{name: "zero_ttl", ttl: 0},
		{name: "negative_ttl", ttl: -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			table := cache2go.Cache(t.Name())
			t.Cleanup(table.Flush)

			var (
				mu         sync.Mutex
				permission = "write"
				restCalls  int
			)
			restServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				perm := permission
				restCalls++
				mu.Unlock()
				resp := gogithub.RepositoryPermissionLevel{Permission: new(perm)}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
			}))
			t.Cleanup(restServer.Close)

			restClient, err := gogithub.NewClient(gogithub.WithEnterpriseURLs(restServer.URL+"/", restServer.URL+"/"))
			require.NoError(t, err)

			gqlClient, gqlTransport := newMockGQLClient("viewer", false)
			cache := NewRepoAccessCache(
				gqlClient,
				restClient,
				WithTTL(tc.ttl),
				WithCacheName(t.Name()),
			)

			// First check: contributor has write access -> content is safe.
			safe, err := cache.IsSafeContent(ctx, "former-contributor", testOwner, testRepo)
			require.NoError(t, err)
			require.True(t, safe)
			require.EqualValues(t, 0, table.Count(), "non-positive TTL must not persist entries in the cache")

			// Revoke contributor's push permission.
			mu.Lock()
			permission = "read"
			mu.Unlock()

			// Second check: with caching disabled, must re-query and detect revoked access immediately.
			safe, err = cache.IsSafeContent(ctx, "former-contributor", testOwner, testRepo)
			require.NoError(t, err)
			require.False(t, safe, "revoked push access must be reflected immediately when TTL disables caching")
			require.EqualValues(t, 2, gqlTransport.CallCount(), "each lookup must query GraphQL when caching is disabled")

			mu.Lock()
			gotRestCalls := restCalls
			mu.Unlock()
			require.EqualValues(t, 2, gotRestCalls, "each lookup must query REST permissions when caching is disabled")

			// Disabled caching must also ignore pre-existing stale entries populated
			// by another instance in the shared table without mutating them.
			mu.Lock()
			permission = "write"
			mu.Unlock()
			cached := NewRepoAccessCache(gqlClient, restClient, WithTTL(time.Minute), WithCacheName(t.Name()))
			info, err := cached.getRepoAccessInfo(ctx, "former-contributor", testOwner, testRepo)
			require.NoError(t, err)
			require.True(t, info.HasPushAccess)
			require.EqualValues(t, 1, table.Count())

			mu.Lock()
			permission = "read"
			mu.Unlock()
			safe, err = cache.IsSafeContent(ctx, "former-contributor", testOwner, testRepo)
			require.NoError(t, err)
			require.False(t, safe, "disabled caching must ignore stale entries from a positive-TTL instance")
			require.EqualValues(t, 1, table.Count())
			cacheItem, err := table.Value(cache.cacheKey(testOwner, testRepo))
			require.NoError(t, err)
			entry, ok := cacheItem.Data().(*repoAccessCacheEntry)
			require.True(t, ok)
			require.True(t, entry.knownUsers["former-contributor"], "disabled caching must leave the existing entry unchanged")
		})
	}
}

func TestRepoAccessCacheNonPositiveTTLUsesFreshViewerLogin(t *testing.T) {
	for _, tc := range []struct {
		name string
		ttl  time.Duration
	}{
		{name: "zero_ttl", ttl: 0},
		{name: "negative_ttl", ttl: -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			var (
				mu            sync.Mutex
				currentViewer = "account-a"
			)
			gqlServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var reqBody struct {
					Query string `json:"query"`
				}
				_ = json.NewDecoder(r.Body).Decode(&reqBody)

				mu.Lock()
				viewer := currentViewer
				mu.Unlock()

				data := map[string]any{
					"viewer": map[string]any{"login": viewer},
				}
				if strings.Contains(reqBody.Query, "repository") {
					data["repository"] = map[string]any{"isPrivate": false}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			}))
			t.Cleanup(gqlServer.Close)

			gqlClient := githubv4.NewEnterpriseClient(gqlServer.URL, gqlServer.Client())
			restClient := newMockRESTServer(t, "read")
			cache := NewRepoAccessCache(
				gqlClient,
				restClient,
				WithTTL(tc.ttl),
				WithCacheName(t.Name()),
			)

			// While authenticated as account-a, content authored by account-a is safe.
			safe, err := cache.IsSafeContent(ctx, "account-a", testOwner, testRepo)
			require.NoError(t, err)
			require.True(t, safe)

			// Simulate a long-lived client switching tokens from account-a to account-b.
			mu.Lock()
			currentViewer = "account-b"
			mu.Unlock()

			// Account-a has no push access and is no longer the viewer, so its content must be rejected.
			safe, err = cache.IsSafeContent(ctx, "account-a", testOwner, testRepo)
			require.NoError(t, err)
			require.False(t, safe, "non-positive TTL must use the fresh viewer login rather than a stale cached viewer")

			// Content authored by the new viewer (account-b) must be trusted.
			safe, err = cache.IsSafeContent(ctx, "account-b", testOwner, testRepo)
			require.NoError(t, err)
			require.True(t, safe)

			// Direct viewerLoginFor lookups must also return the fresh viewer without caching.
			viewer, err := cache.viewerLoginFor(ctx)
			require.NoError(t, err)
			require.Equal(t, "account-b", viewer)
		})
	}
}
