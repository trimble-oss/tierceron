package utils

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

func TestTrcdbTokenName(t *testing.T) {
	for current, want := range map[string]string{
		"config_token_wickerany":        "config_token_wickerany",
		"config_token_dev_unrestricted": "config_token_dev_unrestricted",
		"config_token_QA_unrestricted":  "config_token_dev",
	} {
		core := &coreconfig.CoreConfig{EnvBasis: "dev", CurrentTokenNamePtr: &current}
		if got := *TrcdbTokenName(core); got != want {
			t.Errorf("current %q: got %q, want %q", current, got, want)
		}
	}
}

func TestAutoAuthWickerReadsWickerTokenRecord(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	role := strings.Repeat("a", 36) + ":" + strings.Repeat("b", 36)
	tokenName := "config_token_wickerany"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sys/health":
			fmt.Fprint(w, `{"sealed":false}`)
		case "/v1/auth/approle/login":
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

	tokenCache, err := cache.NewTokenCache("", nil, &server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := tokenCache.AddRoleStr("wicker", &role); err != nil {
		t.Fatal(err)
	}
	driver := &config.DriverConfig{
		CoreConfig: &coreconfig.CoreConfig{
			Insecure:   true,
			TokenCache: tokenCache,
			Log:        log.New(io.Discard, "", 0),
		},
		IsShellCommand: true,
	}
	env, roleName := "dev", "wicker"
	var token *string
	if err := AutoAuth(driver, &tokenName, &token, &env, nil, &roleName, false); err != nil {
		t.Fatal(err)
	}
	if token == nil || *token != "fake-wicker-token" {
		t.Fatal("wicker token was not retrieved")
	}
	if info, ok := tokenCache.GetTokenInfo(tokenName); !ok || !info.ExpirationKnown {
		t.Fatal("wicker token expiration was not cached")
	}
}
