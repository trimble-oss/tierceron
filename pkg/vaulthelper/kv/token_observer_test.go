package kv

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
)

func TestTokenObserverReportsExpiredForbidden(t *testing.T) {
	token, replacement := "old", "new"
	tokens := cache.NewTokenCacheEmpty()
	if err := tokens.AddTokens(map[string]cache.TokenInfo{
		"token": {Token: &token, ExpiresAt: time.Now().Add(-time.Minute), ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	refreshCalled := make(chan struct{}, 1)
	reloader, err := cache.NewTokenReloader(tokens, []string{"token"}, time.Second, func(context.Context) (map[string]cache.TokenInfo, error) {
		refreshCalled <- struct{}{}
		return map[string]cache.TokenInfo{
			"token": {Token: &replacement, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
		}, nil
	}, func(err error) { t.Errorf("refresh failed: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	observers := &tokenObservers{}
	if err := observers.register(reloader, []TokenObservation{{Address: "https://vault.example/prefix", Key: "token"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { defer close(finished); reloader.Run(ctx) }()
	defer func() { cancel(); <-finished }()
	request := func(target, credential string, status int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Vault-Token", credential)
		observers.observe(req, status)
	}
	request("https://vault.example/other", token, http.StatusForbidden)
	request("https://other.example/prefix/v1/secret", token, http.StatusForbidden)
	request("https://vault.example/prefix/v1/secret", "other", http.StatusForbidden)
	request("https://vault.example/prefix/v1/secret", token, http.StatusUnauthorized)
	select {
	case <-refreshCalled:
		t.Fatal("unrelated response triggered refresh")
	default:
	}
	request("https://vault.example/prefix/v1/secret", token, http.StatusForbidden)
	select {
	case <-refreshCalled:
	case <-time.After(time.Second):
		t.Fatal("expired forbidden response was not reported")
	}
}
