package oauth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// newManager wires a Manager to the fake GitHub server. By default the browser
// auto-opens (driving the callback) and Docker detection is off.
func newManager(t *testing.T, f *fakeGitHub) *Manager {
	t.Helper()
	cfg := Config{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		Scopes:       []string{"repo"},
		Endpoint:     f.endpoint(),
	}
	m := NewManager(cfg, testLogger())
	m.openURL = browserGet
	m.inDocker = func() bool { return false }
	return m
}

func TestAuthenticatePKCEViaBrowser(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	assert.Nil(t, out, "browser flow completes without a user action")
	assert.Equal(t, "gho_access", m.AccessToken())

	// PKCE must have been exercised end to end.
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, "S256", f.codeChallengeMethod)
	assert.NotEmpty(t, f.codeChallenge, "authorize must receive a code_challenge")
	assert.NotEmpty(t, f.codeVerifier, "token exchange must send a code_verifier")
	assert.Equal(t, []string{"authorization_code"}, f.grants)
}

func TestAuthenticateRefreshesExpiringGitHubAppToken(t *testing.T) {
	f := newFakeGitHub(t)
	// GitHub App: the initial token expires immediately and carries a refresh
	// token, so the very next read must refresh transparently.
	f.authToken = "ghu_initial"
	f.authRefresh = "ghr_refresh"
	f.authExpires = 1
	f.refreshToken = "ghu_refreshed"
	f.refreshExpires = 3600

	m := newManager(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)

	assert.Equal(t, "ghu_refreshed", m.AccessToken(), "expired token must be refreshed")
	assert.Equal(t, []string{"authorization_code", "refresh_token"}, f.recordedGrants())
}

func TestAuthenticateRotatesAndPreservesRefreshTokens(t *testing.T) {
	f := newFakeGitHub(t)
	f.authToken = "ghu_initial"
	f.authRefresh = "ghr_initial"
	f.authExpires = 1
	f.refreshResponses = []fakeTokenResponse{
		{accessToken: "ghu_first", refreshToken: "ghr_rotated", expiresIn: 3600, refreshTokenExpiresIn: 3600},
		{accessToken: "ghu_second", expiresIn: 3600, refreshTokenExpiresIn: 3600},
		{accessToken: "ghu_third", refreshToken: "ghr_rotated_again", expiresIn: 3600},
		{accessToken: "ghu_fourth", expiresIn: 3600},
	}

	m := newManager(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, "ghu_first", m.AccessToken())

	currentToken := func() *oauth2.Token {
		m.mu.Lock()
		source := m.source
		m.mu.Unlock()
		token, err := source.Token()
		require.NoError(t, err)
		return token
	}
	expireCurrentToken := func() {
		currentToken().Expiry = time.Now().Add(-time.Hour)
	}

	assert.Equal(t, "ghr_rotated", currentToken().RefreshToken)
	expireCurrentToken()
	assert.Equal(t, "ghu_second", m.AccessToken())
	assert.Equal(t, "ghr_rotated", currentToken().RefreshToken, "an omitted refresh token must preserve the prior token")
	expireCurrentToken()
	assert.Equal(t, "ghu_third", m.AccessToken())
	assert.Equal(t, "ghr_rotated_again", currentToken().RefreshToken)
	expireCurrentToken()
	assert.Equal(t, "ghu_fourth", m.AccessToken())
	assert.Equal(t, []string{
		"ghr_initial",
		"ghr_rotated",
		"ghr_rotated",
		"ghr_rotated_again",
	}, f.recordedRefreshRequests())
	assert.Equal(t, []string{
		"authorization_code",
		"refresh_token",
		"refresh_token",
		"refresh_token",
		"refresh_token",
	}, f.recordedGrants())
}

func TestAuthenticateURLElicitation(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	m.openURL = func(string) error { return errors.New("no browser") }

	prompter := &fakePrompter{
		urlCapable: true,
		onURL: func(_ context.Context, p Prompt) error {
			return browserGet(p.URL) // user opens the URL and authorizes
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, prompter)
	require.NoError(t, err)
	assert.Nil(t, out)
	assert.Equal(t, "gho_access", m.AccessToken())

	prompter.mu.Lock()
	defer prompter.mu.Unlock()
	require.Len(t, prompter.urlCalls, 1)
	assert.NotEmpty(t, prompter.urlCalls[0].URL)
}

func TestAuthenticateDeclinedPromptFails(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	m.openURL = func(string) error { return errors.New("no browser") }

	prompter := &fakePrompter{
		urlCapable: true,
		onURL: func(_ context.Context, _ Prompt) error {
			return ErrPromptDeclined
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := m.Authenticate(ctx, prompter)
	require.Error(t, err, "declining the prompt must abort the flow")
	assert.Empty(t, m.AccessToken())
}

func TestAuthenticateUndeliverablePromptFallsBack(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	m.openURL = func(string) error { return errors.New("no browser") }

	// The client advertised URL elicitation but delivering the prompt fails (a
	// transport/protocol error, not a user decision). This must degrade to the
	// manual instructions rather than aborting like a decline does.
	prompter := &fakePrompter{
		urlCapable: true,
		onURL: func(_ context.Context, _ Prompt) error {
			return ErrPromptUnavailable
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, prompter)
	require.NoError(t, err, "an undeliverable prompt must not abort the flow")
	require.NotNil(t, out)
	require.NotNil(t, out.UserAction, "an undeliverable prompt must fall back to a user action")
	assert.NotEmpty(t, out.UserAction.URL)
	assert.Contains(t, out.UserAction.Message, securityAdvisory)

	// A concurrent retry while awaiting the user returns the same fallback action.
	out2, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, out2.UserAction)
	assert.Equal(t, out.UserAction.URL, out2.UserAction.URL)

	// The background flow stayed alive: opening the URL out of band completes it.
	require.NoError(t, browserGet(out.UserAction.URL))
	assert.Equal(t, "gho_access", waitForToken(t, m))
}

func TestAuthenticateLastDitchUserAction(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	m.openURL = func(string) error { return errors.New("no browser") }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// No browser and a nil prompter: the only channel left is a user action
	// returned to the caller.
	out, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, out)
	require.NotNil(t, out.UserAction)
	require.NotEmpty(t, out.FlowID)
	assert.NotEmpty(t, out.UserAction.URL)
	assert.Contains(t, out.UserAction.Message, "open this URL")
	assert.Contains(t, out.UserAction.Message, securityAdvisory,
		"missing URL elicitation should trigger the security advisory")

	// A concurrent retry while awaiting the user returns the same action, not a
	// second flow.
	out2, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, out2.UserAction)
	assert.Equal(t, out.UserAction.URL, out2.UserAction.URL)
	assert.Equal(t, out.FlowID, out2.FlowID)

	// The user opens the URL out of band; the background flow then completes.
	require.NoError(t, browserGet(out.UserAction.URL))
	assert.Equal(t, "gho_access", waitForToken(t, m))
}

func TestAwaitTokenCompletesCurrentFlow(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	m.openURL = func(string) error { return errors.New("no browser") }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, out)
	require.NotNil(t, out.UserAction)
	require.NotEmpty(t, out.FlowID)

	authDone := make(chan error, 1)
	go func() {
		authDone <- browserGet(out.UserAction.URL)
	}()

	awaited, err := m.AwaitToken(ctx, out.FlowID)
	require.NoError(t, err)
	assert.Nil(t, awaited)
	require.NoError(t, <-authDone)
	assert.Equal(t, "gho_access", m.AccessToken())
}

func TestCancelAndAwaitTokenAreFlowScoped(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	m.openURL = func(string) error { return errors.New("no browser") }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotEmpty(t, first.FlowID)

	assert.True(t, m.Cancel(first.FlowID), "the current flow should be cancelled")
	second, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.NotNil(t, second.UserAction)
	require.NotEmpty(t, second.FlowID)
	require.NotEqual(t, first.FlowID, second.FlowID)

	assert.False(t, m.Cancel(first.FlowID), "a stale decline must not cancel the newer flow")
	_, err = m.AwaitToken(ctx, first.FlowID)
	assert.ErrorIs(t, err, ErrStaleAuthorizationFlow)

	authDone := make(chan error, 1)
	go func() {
		authDone <- browserGet(second.UserAction.URL)
	}()
	awaited, err := m.AwaitToken(ctx, second.FlowID)
	require.NoError(t, err)
	assert.Nil(t, awaited)
	require.NoError(t, <-authDone)
	assert.Equal(t, "gho_access", m.AccessToken())
}

func TestCancelAfterFlowCompletionIsNoOp(t *testing.T) {
	t.Run("after token acquired", func(t *testing.T) {
		f := newFakeGitHub(t)
		m := newManager(t, f)
		m.openURL = func(string) error { return errors.New("no browser") }

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		out, err := m.Authenticate(ctx, nil)
		require.NoError(t, err)
		require.NotNil(t, out)
		require.NotNil(t, out.UserAction)
		require.NotEmpty(t, out.FlowID)

		require.NoError(t, browserGet(out.UserAction.URL))
		assert.Equal(t, "gho_access", waitForToken(t, m))

		assert.False(t, m.Cancel(out.FlowID), "cancelling an already-completed flow must return false")
		assert.True(t, m.HasToken())
		assert.Equal(t, "gho_access", m.AccessToken())

		awaited, err := m.AwaitToken(ctx, out.FlowID)
		require.NoError(t, err)
		assert.Nil(t, awaited)
	})

	t.Run("after flow failed preserves error", func(t *testing.T) {
		f := newFakeGitHub(t)
		m := newManager(t, f)
		m.openURL = func(string) error { return errors.New("no browser") }

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		out, err := m.Authenticate(ctx, nil)
		require.NoError(t, err)
		require.NotNil(t, out)
		require.NotNil(t, out.UserAction)
		require.NotEmpty(t, out.FlowID)

		authURL, err := url.Parse(out.UserAction.URL)
		require.NoError(t, err)
		redirectURI := authURL.Query().Get("redirect_uri")
		require.NotEmpty(t, redirectURI)
		require.NoError(t, browserGet(redirectURI+"?error=access_denied"))

		_, err = m.AwaitToken(ctx, out.FlowID)
		require.Error(t, err)
		require.ErrorContains(t, err, "access_denied")

		assert.False(t, m.Cancel(out.FlowID), "cancelling an already-failed flow must return false")

		_, errAfter := m.AwaitToken(ctx, out.FlowID)
		require.Error(t, errAfter)
		assert.NotErrorIs(t, errAfter, ErrStaleAuthorizationFlow)
		assert.NotErrorIs(t, errAfter, context.Canceled)
		assert.ErrorContains(t, errAfter, "access_denied")
	})

	t.Run("terminal refresh error is not retried after failed reauthorization", func(t *testing.T) {
		f := newFakeGitHub(t)
		m := newManager(t, f)
		m.openURL = func(string) error { return errors.New("no browser") }

		failing := &scriptedTokenSource{
			onCall: func(int32) (*oauth2.Token, error) {
				return nil, &oauth2.RetrieveError{ErrorCode: "invalid_grant"}
			},
		}
		m.mu.Lock()
		m.source = failing
		m.tokenGeneration = 1
		m.mu.Unlock()

		assert.False(t, m.HasToken())
		assert.Equal(t, int32(1), failing.calls.Load())

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		out, err := m.Authenticate(ctx, nil)
		require.NoError(t, err)
		require.NotNil(t, out)
		require.NotNil(t, out.UserAction)
		assert.Equal(t, int32(1), failing.calls.Load(), "Authenticate must not retry an already-retired token source")

		authURL, err := url.Parse(out.UserAction.URL)
		require.NoError(t, err)
		redirectURI := authURL.Query().Get("redirect_uri")
		require.NotEmpty(t, redirectURI)
		require.NoError(t, browserGet(redirectURI+"?error=access_denied"))

		_, err = m.AwaitToken(ctx, out.FlowID)
		require.Error(t, err)
		require.ErrorContains(t, err, "access_denied")

		assert.False(t, m.Cancel(out.FlowID))
		assert.False(t, m.HasToken())
		assert.Equal(t, int32(1), failing.calls.Load(), "HasToken must not retry a retired source after reauthorization fails")
	})

	t.Run("retryable refresh error preserves source and recovers", func(t *testing.T) {
		f := newFakeGitHub(t)
		m := newManager(t, f)

		src := &scriptedTokenSource{
			onCall: func(call int32) (*oauth2.Token, error) {
				if call == 1 {
					return nil, &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusServiceUnavailable}}
				}
				return &oauth2.Token{
					AccessToken: "recovered-token",
					TokenType:   "bearer",
					Expiry:      time.Now().Add(time.Hour),
				}, nil
			},
		}
		m.mu.Lock()
		m.source = src
		m.tokenGeneration = 1
		m.mu.Unlock()

		assert.False(t, m.HasToken())
		assert.Equal(t, int32(1), src.calls.Load())

		assert.True(t, m.HasToken(), "preserved source should succeed once the endpoint recovers")
		assert.Equal(t, "recovered-token", m.AccessToken())
	})
}

func TestIsTerminalRefreshError(t *testing.T) {
	retrieveError := func(status int, code string, headers ...string) error {
		re := &oauth2.RetrieveError{ErrorCode: code}
		if status != 0 {
			re.Response = &http.Response{StatusCode: status, Header: make(http.Header)}
			for i := 0; i+1 < len(headers); i += 2 {
				re.Response.Header.Set(headers[i], headers[i+1])
			}
		}
		return re
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"network error", errors.New("network failure"), false},
		{"invalid grant", retrieveError(0, "invalid_grant"), true},
		{"request timeout", retrieveError(http.StatusRequestTimeout, ""), false},
		{"rate limited", retrieveError(http.StatusTooManyRequests, ""), false},
		{"forbidden with retry-after", retrieveError(http.StatusForbidden, "", "Retry-After", "60"), false},
		{"forbidden without retry-after", retrieveError(http.StatusForbidden, ""), true},
		{"server failure", retrieveError(http.StatusInternalServerError, ""), false},
		{"retryable status overrides code", retrieveError(http.StatusServiceUnavailable, "invalid_grant"), false},
		{"server_error code", retrieveError(http.StatusBadRequest, "server_error"), false},
		{"temporarily_unavailable code", retrieveError(http.StatusBadRequest, "temporarily_unavailable"), false},
		{"empty code with client error", retrieveError(http.StatusBadRequest, ""), true},
		{"empty code without response", retrieveError(0, ""), false},
		{"empty code with success status", retrieveError(http.StatusOK, ""), false},
		{"OAuth error with success status", retrieveError(http.StatusOK, "bad_refresh_token"), true},
		{"wrapped invalid grant", &url.Error{Err: retrieveError(0, "invalid_grant")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isTerminalRefreshError(tt.err))
		})
	}
}

func TestRefreshCoordinationAndRecovery(t *testing.T) {
	t.Run("concurrent refresh coordinates terminal retirement without holding manager lock", func(t *testing.T) {
		f := newFakeGitHub(t)
		m := newManager(t, f)

		entered := make(chan struct{})
		release := make(chan struct{})
		joined := make(chan struct{})
		var enterOnce, joinOnce sync.Once
		m.onRefreshJoin = func() { joinOnce.Do(func() { close(joined) }) }
		src := &scriptedTokenSource{
			onCall: func(call int32) (*oauth2.Token, error) {
				if call == 1 {
					enterOnce.Do(func() { close(entered) })
					<-release
					return nil, &oauth2.RetrieveError{ErrorCode: "invalid_grant"}
				}
				return &oauth2.Token{
					AccessToken: "should-not-bypass-retirement",
					TokenType:   "bearer",
					Expiry:      time.Now().Add(time.Hour),
				}, nil
			},
		}
		m.mu.Lock()
		m.source = src
		m.tokenGeneration = 1
		m.mu.Unlock()

		first := make(chan bool, 1)
		go func() {
			first <- m.HasToken()
		}()

		<-entered
		// Manager mutex must not be held while src.Token() is running.
		assert.False(t, m.Cancel(""))

		second := make(chan bool, 1)
		go func() {
			second <- m.HasToken()
		}()
		<-joined

		close(release)
		assert.False(t, <-first)
		assert.False(t, <-second)
		assert.Equal(t, int32(1), src.calls.Load(), "concurrent callers must share the single in-flight refresh")
		assert.Empty(t, m.AccessToken())
	})

	t.Run("HasToken rechecks token generation after blocked refresh fails", func(t *testing.T) {
		f := newFakeGitHub(t)
		m := newManager(t, f)
		staleSource := &blockingTokenSource{
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}
		joined := make(chan struct{})
		var joinOnce sync.Once
		m.onRefreshJoin = func() { joinOnce.Do(func() { close(joined) }) }

		m.mu.Lock()
		m.source = staleSource
		m.status = statusInProgress
		m.flowID = "existing-flow"
		m.done = make(chan struct{})
		m.mu.Unlock()

		first := make(chan bool, 1)
		go func() {
			first <- m.HasToken()
		}()

		<-staleSource.entered

		second := make(chan bool, 1)
		go func() {
			second <- m.HasToken()
		}()
		<-joined

		m.complete("existing-flow", &oauth2.Token{
			AccessToken: "installed-token",
			TokenType:   "bearer",
			Expiry:      time.Now().Add(time.Hour),
		}, nil)
		close(staleSource.release)

		assert.True(t, <-first)
		assert.True(t, <-second)
		assert.Equal(t, "installed-token", m.AccessToken())
	})
}

type scriptedTokenSource struct {
	calls  atomic.Int32
	onCall func(call int32) (*oauth2.Token, error)
}

func (s *scriptedTokenSource) Token() (*oauth2.Token, error) {
	call := s.calls.Add(1)
	return s.onCall(call)
}

type blockingTokenSource struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingTokenSource) Token() (*oauth2.Token, error) {
	s.once.Do(func() { close(s.entered) })
	<-s.release
	return nil, errors.New("stale token source failed")
}

func TestAuthenticateRechecksTokenBeforeStartingFlow(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	staleSource := &blockingTokenSource{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}

	m.mu.Lock()
	m.source = staleSource
	m.status = statusInProgress
	m.flowID = "existing-flow"
	m.done = make(chan struct{})
	m.mu.Unlock()

	type result struct {
		out *Outcome
		err error
	}
	authResult := make(chan result, 1)
	go func() {
		out, err := m.Authenticate(context.Background(), nil)
		authResult <- result{out: out, err: err}
	}()

	<-staleSource.entered
	m.complete("existing-flow", &oauth2.Token{
		AccessToken: "installed-token",
		TokenType:   "bearer",
		Expiry:      time.Now().Add(time.Hour),
	}, nil)
	close(staleSource.release)

	got := <-authResult
	require.NoError(t, got.err)
	assert.Nil(t, got.out)
	assert.Equal(t, "installed-token", m.AccessToken())
	assert.Empty(t, f.recordedGrants(), "a completed concurrent flow must not trigger a redundant authorization")
}

func TestAuthenticateDeviceFlow(t *testing.T) {
	f := newFakeGitHub(t)
	f.deviceToken = "gho_device_token"
	m := newManager(t, f)
	// Inside Docker with a random port, PKCE is impossible, so the device flow
	// is selected.
	m.inDocker = func() bool { return true }
	m.openURL = func(string) error { return errors.New("no browser") }

	prompter := &fakePrompter{urlCapable: true} // shows the code, no action needed

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, prompter)
	require.NoError(t, err)
	assert.Nil(t, out)
	assert.Equal(t, "gho_device_token", m.AccessToken())
	assert.Contains(t, f.recordedGrants(), "urn:ietf:params:oauth:grant-type:device_code")
}

func TestAuthenticateDevicePollingPending(t *testing.T) {
	f := newFakeGitHub(t)
	f.deviceToken = "gho_device_token"
	f.devicePending = 1 // one authorization_pending before success
	m := newManager(t, f)
	m.inDocker = func() bool { return true }
	m.openURL = func(string) error { return errors.New("no browser") }

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	_, err := m.Authenticate(ctx, &fakePrompter{urlCapable: true})
	require.NoError(t, err)
	assert.Equal(t, "gho_device_token", m.AccessToken())
}

func TestAuthenticateHeadlessPrefersDeviceFlow(t *testing.T) {
	f := newFakeGitHub(t)
	f.deviceToken = "gho_device_token"
	m := newManager(t, f)
	// A headless host (no display server) with a random callback port: a PKCE
	// redirect to this machine's localhost is unreachable from a browser on
	// another machine, so device flow must be chosen even though the client can
	// elicit a URL (which would otherwise win over device flow).
	m.openURL = func(string) error { return errNoDisplay }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, &fakePrompter{urlCapable: true})
	require.NoError(t, err)
	assert.Nil(t, out)
	assert.Equal(t, "gho_device_token", m.AccessToken())
	grants := f.recordedGrants()
	assert.Contains(t, grants, "urn:ietf:params:oauth:grant-type:device_code")
	assert.NotContains(t, grants, "authorization_code",
		"headless host must skip the unreachable PKCE authorization-code flow")
}

func TestAuthenticateFixedCallbackPortUnavailableIsFatal(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)

	// Occupy the fixed callback port so the OAuth listener cannot bind it. A held
	// port could belong to another user's process that would receive the redirect,
	// so the flow must fail loudly rather than quietly downgrade to device flow.
	squatter, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer squatter.Close()
	port := squatter.Addr().(*net.TCPAddr).Port
	m.config.CallbackPort = port

	// A browser that would have completed PKCE, proving the abort is caused by the
	// unavailable port and not by a missing display channel.
	m.openURL = browserGet

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := m.Authenticate(ctx, &fakePrompter{urlCapable: true})
	require.Error(t, err)
	assert.Nil(t, out)
	assert.Contains(t, err.Error(), strconv.Itoa(port))
	assert.Empty(t, m.AccessToken())
	// The decisive check: no device-code grant was attempted, so the flow did not
	// silently fall back when the deliberately chosen port was unavailable.
	assert.Empty(t, f.recordedGrants(), "fixed-port bind failure must not fall back to device flow")
}

func TestAuthenticateNoTokenInitially(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)
	assert.False(t, m.HasToken())
	assert.Empty(t, m.AccessToken())
}

func TestAuthenticateSingleFlight(t *testing.T) {
	f := newFakeGitHub(t)
	m := newManager(t, f)

	// Hold the owner inside begin() (browser open blocks) so a concurrent caller
	// observes the in-progress flow rather than starting its own.
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	m.openURL = func(u string) error {
		once.Do(func() { close(entered) })
		<-release
		return browserGet(u)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ownerDone := make(chan error, 1)
	go func() {
		_, err := m.Authenticate(ctx, nil)
		ownerDone <- err
	}()

	<-entered // owner is now mid-flow with status "starting"

	out, err := m.Authenticate(ctx, nil)
	require.NoError(t, err)
	require.NotNil(t, out.UserAction)
	assert.Contains(t, out.UserAction.Message, "already in progress")

	close(release)
	require.NoError(t, <-ownerDone)

	assert.Equal(t, "gho_access", waitForToken(t, m))
	// Exactly one authorization happened despite the concurrent callers.
	assert.Equal(t, []string{"authorization_code"}, f.recordedGrants())
}
