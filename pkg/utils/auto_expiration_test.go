package utils

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

func TestAutoAuthKeepsCachedTokenWhenExpirationLookupFails(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	roleName, tokenName, env := "moso", "config_token_dev_unrestricted", "dev"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sys/health":
			fmt.Fprint(w, `{"sealed":false}`)
		case "/v1/auth/approle/login":
			fmt.Fprint(w, `{"auth":{"client_token":"fake-role-token"}}`)
		case "/v1/super-secrets/data/moso/tokens":
			fmt.Fprint(w, `{"data":{"data":{"config_token_dev_unrestricted":"new-token"}}}`)
		case "/v1/auth/token/lookup-self":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":["permission denied"]}`)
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
	role := strings.Repeat("a", 36) + ":" + strings.Repeat("b", 36)
	if err := tokens.AddRoleStr(roleName, &role); err != nil {
		t.Fatal(err)
	}
	old := "old-token"
	expires := time.Now().Add(time.Hour)
	if err := tokens.AddTokens(map[string]cache.TokenInfo{
		tokenName: {Token: &old, ExpiresAt: expires, ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}
	currentName := "another-token"
	driver := &config.DriverConfig{
		CoreConfig: &coreconfig.CoreConfig{
			Insecure: true, TokenCache: tokens, CurrentTokenNamePtr: &currentName, Log: log.New(io.Discard, "", 0),
		},
		IsShellCommand: true,
	}
	if err := AutoAuth(driver, &tokenName, nil, &env, nil, &roleName, false); err == nil {
		t.Fatal("expiration lookup failure was accepted")
	}
	info, ok := tokens.GetTokenInfo(tokenName)
	if !ok || info.Token != &old || !info.ExpirationKnown || !info.ExpiresAt.Equal(expires) {
		t.Fatal("failed lookup changed cached token or expiration")
	}
}
