package kv

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/vault/api"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
)

func TestModifierRefreshesChangedCachedToken(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Vault-Token") != "new-token" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":["permission denied"]}`)
			return
		}
		fmt.Fprint(w, `{"data":{"ok":true}}`)
	}))
	defer server.Close()

	oldToken := "old-token"
	tokens, err := cache.NewTokenCache("config", &oldToken, &server.URL)
	if err != nil {
		t.Fatal(err)
	}
	mod, err := NewModifierFromCoreConfig(&coreconfig.CoreConfig{
		Insecure: true, TokenCache: tokens, Log: log.New(io.Discard, "", 0),
	}, "config", "dev", true)
	if err != nil {
		t.Fatal(err)
	}
	mod.startTokenRefresh(tokens, "config", 10*time.Millisecond)
	defer mod.Release()

	if _, err := mod.client.Logical().Read("example"); err == nil {
		t.Fatal("expected 403 with old token")
	}
	time.Sleep(50 * time.Millisecond)
	if mod.client.Token() != oldToken || requests.Load() != 1 {
		t.Fatal("unchanged token caused a refresh request")
	}

	tokens.RemoveToken("config")
	time.Sleep(30 * time.Millisecond)
	if mod.client.Token() != oldToken || requests.Load() != 1 {
		t.Fatal("missing cache entry changed the client token")
	}

	newToken := "new-token"
	if err := tokens.AddToken("config", &newToken); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for mod.client.Token() != newToken && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if mod.client.Token() != newToken {
		t.Fatal("modifier did not pick up the replacement token")
	}
	if _, err := mod.client.Logical().Read("example"); err != nil {
		t.Fatalf("request with replacement token failed: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatal("refresh made an unexpected Vault request")
	}
}

func TestReleasedModifierStopsTokenRefresh(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	oldToken := "old-token"
	tokens, err := cache.NewTokenCache("config", &oldToken, &server.URL)
	if err != nil {
		t.Fatal(err)
	}

	mod, err := NewModifierFromCoreConfig(&coreconfig.CoreConfig{
		Insecure: true, TokenCache: tokens, Log: log.New(io.Discard, "", 0),
	}, "config", "dev", true)
	if err != nil {
		t.Fatal(err)
	}
	mod.startTokenRefresh(tokens, "config", 10*time.Millisecond)
	mod.Release()

	otherToken := "other-token"
	reused, err := NewModifier(true, &otherToken, &server.URL, "dev", nil, true, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	defer reused.Release()
	if reused != mod {
		t.Fatal("expected the released modifier to be reused")
	}
	newToken := "new-token"
	if err := tokens.AddToken("config", &newToken); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if reused.client.Token() != otherToken {
		t.Fatal("previous cache refreshed a reused modifier")
	}
}

func TestAbandonedModifierStopsTokenRefresh(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	client, err := api.NewClient(&api.Config{Address: "http://127.0.0.1:8200"})
	if err != nil {
		t.Fatal(err)
	}
	tokens := cache.NewTokenCacheEmpty()
	done := func() <-chan struct{} {
		mod := &Modifier{client: client}
		mod.startTokenRefresh(tokens, "config", 10*time.Millisecond)
		return mod.tokenRefresh.done
	}()
	deadline := time.After(2 * time.Second)
	for {
		runtime.GC()
		select {
		case <-done:
			return
		case <-deadline:
			t.Fatal("abandoned modifier's refresh loop did not stop")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
