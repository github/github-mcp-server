package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

type gatedRefreshSource struct {
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (s *gatedRefreshSource) Token() (*oauth2.Token, error) {
	if s.calls.Add(1) == 1 {
		close(s.started)
	}
	<-s.release
	return &oauth2.Token{AccessToken: "refreshed-token", Expiry: time.Now().Add(time.Hour)}, nil
}

func TestCanceledAuthorizationDoesNotWaitForTokenRefresh(t *testing.T) {
	const flowID = "authorized-flow"
	for _, tc := range []struct {
		name string
		wait func(context.Context, *Manager) (*Outcome, error)
	}{
		{name: "authenticate", wait: func(ctx context.Context, m *Manager) (*Outcome, error) { return m.Authenticate(ctx, nil) }},
		{name: "await token", wait: func(ctx context.Context, m *Manager) (*Outcome, error) { return m.AwaitToken(ctx, flowID) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source := &gatedRefreshSource{started: make(chan struct{}), release: make(chan struct{})}
				m := NewManager(Config{}, testLogger())
				m.flowID, m.source = flowID, source
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				canceled := make(chan error, 1)
				go func() {
					_, err := tc.wait(ctx, m)
					canceled <- err
				}()
				<-source.started
				active := make(chan string, 1)
				go func() { active <- m.AccessToken() }()
				synctest.Wait()

				cancel()
				synctest.Wait()
				select {
				case err := <-canceled:
					assert.ErrorIs(t, err, context.Canceled)
				default:
					t.Error("canceled authorization still waits for the token source")
				}
				assert.Zero(t, len(active), "the active caller still needs the token")
				assert.EqualValues(t, 1, source.calls.Load(), "both callers share one refresh")

				close(source.release)
				assert.Equal(t, "refreshed-token", <-active)
			})
		})
	}
}

func TestAlreadyCanceledAuthorizationDoesNotStartTokenRefresh(t *testing.T) {
	source := &gatedRefreshSource{started: make(chan struct{}), release: make(chan struct{})}
	close(source.release)
	m := NewManager(Config{}, testLogger())
	m.source = source
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := m.Authenticate(ctx, nil)
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, source.calls.Load())
}

type observedContextCheck struct {
	context.Context
	afterCheck func()
}

func (c observedContextCheck) Err() error {
	err := c.Context.Err()
	if err == nil {
		c.afterCheck()
	}
	return err
}

func TestTokenLookupRechecksCancellationAfterLock(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token *oauth2.Token
	}{
		{name: "cached token", token: &oauth2.Token{AccessToken: "cached-token"}},
		{name: "refresh needed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source := &gatedRefreshSource{started: make(chan struct{}), release: make(chan struct{})}
				close(source.release)
				m := NewManager(Config{}, testLogger())
				m.source, m.token = source, tc.token
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				checked := make(chan struct{})
				caller := observedContextCheck{Context: ctx, afterCheck: func() { close(checked) }}
				result := make(chan error, 1)

				m.mu.Lock()
				go func() {
					token, err := m.AccessTokenContext(caller)
					assert.Empty(t, token)
					result <- err
				}()
				<-checked
				cancel()
				m.mu.Unlock()

				assert.ErrorIs(t, <-result, context.Canceled)
				synctest.Wait()
				assert.Zero(t, source.calls.Load(), "canceled caller started a refresh")
			})
		})
	}
}

func TestAuthenticateRechecksCancellationBeforeStartingLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &blockingTokenSource{entered: make(chan struct{}), release: make(chan struct{})}
		m := NewManager(Config{}, testLogger())
		m.source = source
		m.inDocker = func() bool {
			t.Error("canceled caller started preparing a login")
			return true
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		checked := make(chan struct{})
		resume := make(chan struct{})
		caller := observedContextCheck{Context: ctx, afterCheck: func() {
			select {
			case <-source.entered:
				// Let the refresh result finish its cancellation check before canceling.
				close(checked)
				<-resume
			default:
			}
		}}
		result := make(chan error, 1)
		go func() {
			out, err := m.Authenticate(caller, nil)
			assert.Nil(t, out)
			result <- err
		}()
		<-source.entered
		close(source.release)
		<-checked
		m.mu.Lock()
		cancel()
		close(resume)
		m.mu.Unlock()

		assert.ErrorIs(t, <-result, context.Canceled)
		assert.Empty(t, m.flowID, "canceled caller claimed a login flow")
	})
}

type refreshWaitContext struct {
	context.Context
	waiting chan<- struct{}
}

func (c refreshWaitContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestRefreshKeepsRotatedCredentialAfterAllWaitersCancel(t *testing.T) {
	const (
		flowID      = "authorized-flow"
		original    = "original-refresh-token"
		rotated     = "rotated-refresh-token"
		waiterCount = 2
	)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	requests := make(chan string, 2)
	release := make(chan struct{})
	var originalUsed atomic.Bool
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.Form.Get("grant_type") != "refresh_token" {
			t.Error("expected a refresh-token POST")
			http.Error(w, "unexpected token request", http.StatusBadRequest)
			return
		}
		token := r.Form.Get("refresh_token")
		select {
		case requests <- token:
		case <-ctx.Done():
			return
		}
		switch token {
		case original:
			if originalUsed.Swap(true) {
				http.Error(w, "refresh token already rotated", http.StatusBadRequest)
				return
			}
			select {
			case <-release:
				// OAuth2 treats an access token with one second left as expired.
				writeToken(w, "first-access-token", rotated, 1)
			case <-r.Context().Done():
			case <-ctx.Done():
			}
		case rotated:
			writeToken(w, "second-access-token", "", 3600)
		default:
			http.Error(w, "unexpected refresh token", http.StatusBadRequest)
		}
	}))
	t.Cleanup(endpoint.Close)

	m := NewManager(Config{
		ClientID: "client-id",
		Endpoint: oauth2.Endpoint{TokenURL: endpoint.URL, AuthStyle: oauth2.AuthStyleInParams},
	}, testLogger())
	m.flowID = flowID
	m.complete(flowID, &oauth2.Token{
		AccessToken: "expired-access-token", RefreshToken: original, Expiry: time.Now().Add(-time.Hour),
	}, nil)

	waiters, cancel := context.WithCancel(ctx)
	defer cancel()
	waiting := make(chan struct{}, waiterCount)
	finished := make(chan error, waiterCount)
	for range waiterCount {
		go func() {
			_, err := m.AccessTokenContext(refreshWaitContext{Context: waiters, waiting: waiting})
			finished <- err
		}()
	}
	for range waiterCount {
		select {
		case <-waiting:
		case <-ctx.Done():
			t.Fatal("caller did not wait for the shared refresh")
		}
	}
	select {
	case token := <-requests:
		require.Equal(t, original, token)
	case <-ctx.Done():
		t.Fatal("initial token refresh did not reach the endpoint")
	}
	m.mu.Lock()
	refresh := m.refresh
	m.mu.Unlock()
	require.NotNil(t, refresh)

	cancel()
	for range waiterCount {
		select {
		case err := <-finished:
			require.ErrorIs(t, err, context.Canceled)
		case <-ctx.Done():
			t.Fatal("caller did not cancel while the token response was held")
		}
	}
	select {
	case <-refresh.done:
		t.Fatal("shared refresh ended before the token response was released")
	default:
	}
	close(release)
	select {
	case <-refresh.done:
	case <-ctx.Done():
		t.Fatal("shared refresh did not finish after all callers canceled")
	}

	token, err := m.AccessTokenContext(ctx)
	require.NoError(t, err)
	select {
	case sent := <-requests:
		assert.Equal(t, rotated, sent, "later refresh must use the rotated credential")
	default:
		t.Error("later refresh did not reach the endpoint")
	}
	assert.Empty(t, requests, "expected exactly two refresh requests")
	require.Equal(t, "second-access-token", token)
}

func TestNewAuthorizationSupersedesPendingTokenRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const flowID = "new-authorization"
		const installedToken = "installed-token"
		source := &gatedRefreshSource{started: make(chan struct{}), release: make(chan struct{})}
		m := NewManager(Config{}, testLogger())
		m.flowID, m.source = flowID, source
		waiters := make(chan string, 2)
		go func() { waiters <- m.AccessToken() }()
		<-source.started
		go func() { waiters <- m.AccessToken() }()
		synctest.Wait()
		assert.EqualValues(t, 1, source.calls.Load(), "both callers share the old refresh")

		m.complete(flowID, &oauth2.Token{AccessToken: installedToken, Expiry: time.Now().Add(time.Hour)}, nil)
		synctest.Wait()
		for range 2 {
			select {
			case got := <-waiters:
				assert.Equal(t, installedToken, got)
			default:
				t.Error("installed token did not wake a caller waiting on the old refresh")
			}
		}

		close(source.release)
		synctest.Wait()
		assert.Equal(t, installedToken, m.AccessToken(), "the old refresh cannot replace the installed token")
	})
}

func TestRetiredAuthorizationStopsWaitingForSharedRefresh(t *testing.T) {
	const flowID = "active-flow"
	for _, tc := range []struct {
		name string
		wait func(*Manager, context.Context, string) (*Outcome, error)
	}{
		{name: "await token", wait: (*Manager).AwaitToken},
		{name: "flow outcome", wait: (*Manager).outcomeAfterFlow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				source := &gatedRefreshSource{started: make(chan struct{}), release: make(chan struct{})}
				m := NewManager(Config{}, testLogger())
				m.flowID, m.status, m.source = flowID, statusInProgress, source
				waiter := make(chan error, 1)
				go func() {
					_, err := tc.wait(m, t.Context(), flowID)
					waiter <- err
				}()
				<-source.started
				peer := make(chan string, 1)
				go func() { peer <- m.AccessToken() }()
				synctest.Wait()

				assert.True(t, m.Cancel(flowID))
				synctest.Wait()
				select {
				case err := <-waiter:
					assert.ErrorIs(t, err, ErrStaleAuthorizationFlow)
				default:
					t.Error("retired authorization still waits for the shared refresh")
				}
				assert.Empty(t, peer)
				close(source.release)
				assert.Equal(t, "refreshed-token", <-peer)
				assert.EqualValues(t, 1, source.calls.Load())
			})
		})
	}
}

func TestAwaitTokenDoesNotJoinReplacementFlowRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const oldFlow = "old-flow"
		m := NewManager(Config{}, testLogger())
		m.flowID, m.status = oldFlow, statusInProgress
		lookupStarted := make(chan struct{})
		resume := make(chan struct{})
		ctx := observedContextCheck{Context: t.Context(), afterCheck: func() {
			select {
			case <-lookupStarted:
				return
			default:
				// Pause after AwaitToken checks the ID, before the lookup locks again.
				close(lookupStarted)
				<-resume
			}
		}}
		waiter := make(chan error, 1)
		go func() {
			_, err := m.AwaitToken(ctx, oldFlow)
			waiter <- err
		}()
		<-lookupStarted
		assert.True(t, m.Cancel(oldFlow))
		source := &gatedRefreshSource{started: make(chan struct{}), release: make(chan struct{})}
		m.mu.Lock()
		m.setFlowID("replacement-flow")
		m.source = source
		m.tokenGeneration++
		m.mu.Unlock()
		peer := make(chan string, 1)
		go func() { peer <- m.AccessToken() }()
		<-source.started
		close(resume)
		synctest.Wait()
		select {
		case err := <-waiter:
			assert.ErrorIs(t, err, ErrStaleAuthorizationFlow)
		default:
			t.Error("obsolete caller joined the replacement flow's refresh")
		}
		close(source.release)
		assert.Equal(t, "refreshed-token", <-peer)
	})
}
