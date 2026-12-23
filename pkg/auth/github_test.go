package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/fastschema/fs"
	"github.com/fastschema/fastschema/pkg/auth"
	"github.com/stretchr/testify/assert"
)

func TestNewGithubAuthProvider(t *testing.T) {
	redirectURL := "http://localhost:8080/api/auth/github/callback"
	authProvider, err := auth.NewGithubAuthProvider(fs.Map{}, redirectURL)
	assert.Error(t, err)
	assert.Nil(t, authProvider)

	authProvider = createGithubAuth()
	assert.NotNil(t, authProvider)
	assert.Equal(t, "github", authProvider.Name())
}

func TestGithubLogin(t *testing.T) {
	mockContext := &mockContext{}
	ga := createGithubAuth()
	_, err := ga.Login(mockContext)
	assert.NoError(t, err)
	assert.Contains(t, mockContext.redirectURL, "github.com/login/oauth/authorize")
	assert.Contains(t, mockContext.redirectURL, "client_id")
	assert.Contains(t, mockContext.redirectURL, "redirect_uri")
}

func TestGithubCallbackNoCode(t *testing.T) {
	ga := createGithubAuth()
	_, err := ga.Callback(&mockContext{})
	assert.ErrorContains(t, err, "callback code is empty")
}

func TestGithubAuthCallbackError(t *testing.T) {
	// Case 1: Access token server error
	accessTokenServer := createAuthProviderTestSever(func(w RW) {
		w.WriteHeader(http.StatusBadRequest)
	})
	defer accessTokenServer.Close()

	ga := createGithubAuth(fs.Map{"access_token_url": accessTokenServer.URL})
	_, err := ga.Callback(&mockContext{args: map[string]string{"code": "mockCode"}})
	assert.ErrorContains(t, err, "request failed with status code")

	// Case 2: Access token success and get user error
	accessTokenServer = createAuthProviderTestSever(func(w RW) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token": "mock"}`))
	})
	defer accessTokenServer.Close()

	config := fs.Map{"access_token_url": accessTokenServer.URL}
	getUserServer := createAuthProviderTestSever(func(w RW) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer getUserServer.Close()
	config["user_info_url"] = getUserServer.URL
	ga = createGithubAuth(config)
	_, err = ga.Callback(&mockContext{args: map[string]string{"code": "mockCode"}})
	assert.ErrorContains(t, err, "request failed with status code")
}

func TestGithubAuthCallbackSuccess(t *testing.T) {
	accessTokenServer := createAuthProviderTestSever(func(w RW) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token": "mock"}`))
	})
	defer accessTokenServer.Close()
	config := fs.Map{"access_token_url": accessTokenServer.URL}

	getUserServer := createAuthProviderTestSever(func(w RW) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"login": "testuser",
			"id": 12345,
			"avatar_url": "https://example.com/avatar.jpg",
			"name": "Test User",
			"blog": "https://example.com",
			"email": "testuser@site.local",
			"bio": "Test user bio"
		}`))
	})
	defer getUserServer.Close()
	config["user_info_url"] = getUserServer.URL
	ga := createGithubAuth(config)
	user, err := ga.Callback(&mockContext{args: map[string]string{"code": "mockCode"}})
	assert.NoError(t, err)
	assert.NotNil(t, user)
	assert.Equal(t, "testuser", user.Username)
}

func TestGithubVerifyIDToken(t *testing.T) {
	ga := createGithubAuth()

	// Case 1: Not implemented
	user, err := ga.VerifyIDToken(nil, fs.IDToken{})
	assert.ErrorContains(t, err, "not implemented")
	assert.Nil(t, user)
}

func oauthServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

func TestGithubUserWithoutID(t *testing.T) {
	accessTokenURL := oauthServer(t, func(w RW, _ *http.Request) { _, _ = w.Write([]byte(`{"access_token":"mock"}`)) })
	userURL := oauthServer(t, func(w RW, _ *http.Request) { _, _ = w.Write([]byte(`{"message":"no user"}`)) })
	ga := createGithubAuth(fs.Map{"access_token_url": accessTokenURL, "user_info_url": userURL})
	user, err := ga.Callback(&mockContext{args: map[string]string{"code": "mockCode"}})
	assert.Error(t, err)
	assert.Nil(t, user)
}

func TestSendRequestLimits(t *testing.T) {
	t.Run("size", func(t *testing.T) {
		url := oauthServer(t, func(w RW, _ *http.Request) {
			_, _ = w.Write([]byte(`{"login":"` + strings.Repeat("x", 2<<20) + `"}`))
		})
		_, err := auth.SendRequest[auth.GithubUserResponse]("GET", url, nil, nil)
		assert.ErrorContains(t, err, "too large")
	})

	t.Run("time", func(t *testing.T) {
		auth.SetRequestTimeout(t, 200*time.Millisecond)
		release := make(chan struct{})
		url := oauthServer(t, func(RW, *http.Request) { <-release })
		defer close(release)
		done := make(chan error, 1)
		go func() {
			_, err := auth.SendRequest[auth.GithubUserResponse]("GET", url+"?access_token=secret", nil, nil)
			done <- err
		}()
		select {
		case err := <-done:
			assert.Error(t, err)
			assert.NotContains(t, err.Error(), "secret")
		case <-time.After(5 * time.Second):
			t.Fatal("the request waits forever")
		}
	})

	t.Run("time of the Google token exchange", func(t *testing.T) {
		auth.SetRequestTimeout(t, 200*time.Millisecond)
		release := make(chan struct{})
		url := oauthServer(t, func(RW, *http.Request) { <-release })
		defer close(release)
		done := make(chan error, 1)
		go func() {
			_, err := createGoogleAuth(fs.Map{"access_token_url": url}).
				Callback(&mockContext{args: map[string]string{"code": "mockCode"}})
			done <- err
		}()
		select {
		case err := <-done:
			assert.Error(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("the request waits forever")
		}
	})
}
