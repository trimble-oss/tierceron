//go:build trcshkernel && !trcshkernelz

package hive

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

func TestTrcdbWickerBootstrap(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	var failAuth atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sys/health":
			fmt.Fprint(w, `{"sealed":false}`)
		case "/v1/auth/approle/login":
			if failAuth.Load() {
				http.Error(w, "authentication failed", http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"auth":{"client_token":"fake-role-token"}}`)
		case "/v1/super-secrets/data/wicker/tokens":
			fmt.Fprint(w, `{"data":{"data":{"config_token_wickerany":"fake-wicker-token"}}}`)
		case "/v1/auth/token/lookup-self":
			fmt.Fprint(w, `{"data":{"expire_time":"2030-01-02T03:04:05Z"}}`)
		default:
			t.Errorf("unexpected Vault path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tokens, err := cache.NewTokenCache("", nil, &server.URL)
	if err != nil {
		t.Fatal(err)
	}
	driver := &config.DriverConfig{CoreConfig: &coreconfig.CoreConfig{
		EnvBasis: "dev", TokenCache: tokens, Insecure: true, Log: log.New(io.Discard, "", 0),
	}}
	if _, used, err := trcdbWickerBootstrap("other", driver); used || err != nil {
		t.Fatal("wicker bootstrap affected an unrelated plugin")
	}
	if _, used, err := trcdbWickerBootstrap("trcdb", driver); !used || err == nil {
		t.Fatal("trcdb accepted a missing wicker role")
	}
	role := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa:bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	if err := tokens.AddRoleStr("wicker", &role); err != nil {
		t.Fatal(err)
	}
	boot, used, err := trcdbWickerBootstrap("trcdb", driver)
	if err != nil || !used {
		t.Fatalf("wicker bootstrap failed: %v", err)
	}
	token := boot.CoreConfig.TokenCache.GetToken("config_token_dev_unrestricted")
	if token == nil || *token != "fake-wicker-token" {
		t.Fatal("flow bootstrap did not receive the wicker token")
	}
	if boot.CoreConfig.CurrentTokenNamePtr == nil || *boot.CoreConfig.CurrentTokenNamePtr != "config_token_dev_unrestricted" {
		t.Fatal("flow bootstrap selected the wrong token")
	}
	if tokens.GetToken("config_token_dev_unrestricted") != nil {
		t.Fatal("flow token leaked into the kernel token cache")
	}
	cachedRole := tokens.GetRole("wicker")
	if cachedRole == nil || len(*cachedRole) != 2 || (*cachedRole)[0] != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" || (*cachedRole)[1] != "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb" {
		t.Fatal("flow bootstrap changed the kernel's wicker role")
	}
	failAuth.Store(true)
	if _, used, err := trcdbWickerBootstrap("trcdb", driver); !used || err == nil {
		t.Fatal("trcdb accepted failed wicker authentication")
	}
}

func TestRefreshExpiredWickerTokens(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	var deny, rotated, expiredReplacement atomic.Bool
	var logins atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sys/health":
			fmt.Fprint(w, `{"sealed":false}`)
		case "/v1/auth/approle/login":
			logins.Add(1)
			if deny.Load() {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"errors":["permission denied"]}`)
				return
			}
			fmt.Fprint(w, `{"auth":{"client_token":"fake-role-token"}}`)
		case "/v1/super-secrets/data/wicker/tokens":
			token := "old-token"
			if rotated.Load() {
				token = "new-token"
			}
			fmt.Fprintf(w, `{"data":{"data":{"config_token_wickerany":%q}}}`, token)
		case "/v1/auth/token/lookup-self":
			expiry := "2030-01-02T03:04:05Z"
			if expiredReplacement.Load() {
				expiry = "2020-01-02T03:04:05Z"
			}
			fmt.Fprintf(w, `{"data":{"expire_time":%q}}`, expiry)
		default:
			t.Errorf("unexpected Vault path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tokens, err := cache.NewTokenCache("", nil, &server.URL)
	if err != nil {
		t.Fatal(err)
	}
	role := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa:bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	if err := tokens.AddRoleStr("wicker", &role); err != nil {
		t.Fatal(err)
	}
	driver := &config.DriverConfig{CoreConfig: &coreconfig.CoreConfig{
		EnvBasis: "dev", TokenCache: tokens, Insecure: true, Log: log.New(io.Discard, "", 0),
	}}
	boot, _, err := trcdbWickerBootstrap("trcdb", driver)
	if err != nil {
		t.Fatal(err)
	}
	const key, alias = "config_token_wickerany", "config_token_dev_unrestricted"
	cached := boot.CoreConfig.TokenCache
	old, ok := cached.GetTokenInfo(key)
	if !ok || !old.ExpirationKnown {
		t.Fatal("wicker expiration was not cached")
	}
	aliasInfo, ok := cached.GetTokenInfo(alias)
	if !ok || !aliasInfo.ExpirationKnown || !aliasInfo.ExpiresAt.Equal(old.ExpiresAt) {
		t.Fatal("wicker alias expiration was not cached")
	}
	if refreshed, err := refreshExpiredWickerTokens(boot, time.Now()); err != nil || refreshed || logins.Load() != 1 {
		t.Fatalf("valid token unexpectedly refreshed: refreshed=%t err=%v logins=%d", refreshed, err, logins.Load())
	}
	nonExpiring := old
	nonExpiring.ExpiresAt = time.Time{}
	if err := cached.AddTokens(map[string]cache.TokenInfo{key: nonExpiring, alias: nonExpiring}); err != nil {
		t.Fatal(err)
	}
	if refreshed, err := refreshExpiredWickerTokens(boot, time.Now()); err != nil || refreshed || logins.Load() != 1 {
		t.Fatal("non-expiring token was refreshed")
	}
	old.ExpiresAt = time.Now().Add(-time.Minute)
	if err := cached.AddTokens(map[string]cache.TokenInfo{key: old, alias: old}); err != nil {
		t.Fatal(err)
	}
	expiredReplacement.Store(true)
	if refreshed, err := refreshExpiredWickerTokens(boot, time.Now()); err == nil || refreshed {
		t.Fatal("expired replacement token was accepted")
	}
	expiredReplacement.Store(false)
	deny.Store(true)
	if refreshed, err := refreshExpiredWickerTokens(boot, time.Now()); err == nil || refreshed {
		t.Fatal("failed role authentication was accepted")
	}
	for _, name := range []string{key, alias} {
		info, ok := cached.GetTokenInfo(name)
		if !ok || info.Token != old.Token || !info.ExpiresAt.Equal(old.ExpiresAt) {
			t.Fatalf("failed refresh changed %s", name)
		}
	}
	deny.Store(false)
	rotated.Store(true)
	if refreshed, err := refreshExpiredWickerTokens(boot, time.Now()); err != nil || !refreshed {
		t.Fatalf("rotated token was not refreshed: %v", err)
	}
	for _, name := range []string{key, alias} {
		info, ok := cached.GetTokenInfo(name)
		if !ok || info.Token == nil || *info.Token != "new-token" || !info.ExpirationKnown {
			t.Fatalf("replacement missing from %s", name)
		}
	}
	before := logins.Load()
	if refreshed, err := refreshExpiredWickerTokens(boot, time.Now()); err != nil || refreshed || logins.Load() != before {
		t.Fatal("replacement token was refreshed again")
	}

	expired, ok := cached.GetTokenInfo(key)
	if !ok {
		t.Fatal("missing replacement token")
	}
	expired.ExpiresAt = time.Now().Add(-time.Minute)
	if err := cached.AddTokens(map[string]cache.TokenInfo{key: expired, alias: expired}); err != nil {
		t.Fatal(err)
	}
	notifyDynamicWickerTokens()
	deadline := time.After(5 * time.Second)
	for {
		current, ok := cached.GetTokenInfo(key)
		if ok && current.Token != expired.Token && current.ExpiresAt.After(time.Now()) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("dynamic reload notification did not refresh the expired token")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
