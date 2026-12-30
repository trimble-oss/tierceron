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

func TestAutoAuthCuratorRoleTokenRecords(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	for _, tc := range []struct {
		role      string
		tokenName string
	}{
		{role: "moso", tokenName: "config_token_dev_unrestricted"},
		{role: "sasa", tokenName: "config_token_pluginany"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/sys/health":
					fmt.Fprint(w, `{"sealed":false}`)
				case "/v1/auth/approle/login":
					fmt.Fprint(w, `{"auth":{"client_token":"fake-role-token"}}`)
				case "/v1/super-secrets/data/" + tc.role + "/tokens":
					fmt.Fprintf(w, `{"data":{"data":{%q:"fake-token"}}}`, tc.tokenName)
				case "/v1/auth/token/lookup-self":
					if r.Header.Get("X-Vault-Token") != "fake-token" {
						t.Error("lookup used the wrong token")
					}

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
			role := strings.Repeat("a", 36) + ":" + strings.Repeat("b", 36)
			if err := tokens.AddRoleStr(tc.role, &role); err != nil {
				t.Fatal(err)
			}
			driver := &config.DriverConfig{
				CoreConfig: &coreconfig.CoreConfig{
					Insecure: true, TokenCache: tokens, Log: log.New(io.Discard, "", 0),
				},
				IsShellCommand: true,
			}
			env := "dev"
			var token *string
			if err := AutoAuth(driver, &tc.tokenName, &token, &env, nil, &tc.role, false); err != nil {
				t.Fatal(err)
			}
			if token == nil || *token != "fake-token" {
				t.Fatal("role token was not retrieved")
			}
			info, ok := tokens.GetTokenInfo(tc.tokenName)
			if !ok || !info.ExpirationKnown || info.ExpiresAt.Format("2006-01-02T15:04:05Z07:00") != "2030-01-02T03:04:05Z" {
				t.Fatal("role token expiration was not cached")
			}
		})
	}
}
