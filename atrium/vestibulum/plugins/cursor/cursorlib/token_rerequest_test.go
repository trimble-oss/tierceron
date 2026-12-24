package cursorlib

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/vault/api"
	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

func TestCursorRerequestsTokensOnlyOnForbidden(t *testing.T) {
	oldToken, oldCert, newToken, newCert := "old-token", "old-cert", "new-token", "new-cert"
	for _, tc := range []struct {
		name        string
		status      int
		fail        bool
		wantRefresh bool
		wantErr     bool
	}{
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "forbidden", status: http.StatusForbidden, wantRefresh: true},
		{name: "incomplete pair", status: http.StatusForbidden, fail: true, wantRefresh: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens := cache.NewTokenCacheEmpty()
			if err := tokens.AddTokens(map[string]cache.TokenInfo{
				"token": {Token: &oldToken}, "ctoken": {Token: &oldCert},
			}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			triggered, err := refreshCursorTokensOnForbidden(
				fmt.Errorf("read failed: %w", &api.ResponseError{StatusCode: tc.status}), tokens,
				func(field string) (*string, error) {
					calls++
					if field == "token" {
						return &newToken, nil
					}
					if tc.fail {
						return nil, errors.New("curator unavailable")
					}
					return &newCert, nil
				})
			if triggered != tc.wantRefresh || (err != nil) != tc.wantErr {
				t.Fatalf("triggered=%t, err=%v", triggered, err)
			}
			if (!tc.wantRefresh && calls != 0) || (tc.wantRefresh && calls != 2) {
				t.Fatalf("unexpected curator query count: %d", calls)
			}
			wantToken, wantCert := &oldToken, &oldCert
			if tc.wantRefresh && !tc.wantErr {
				wantToken, wantCert = &newToken, &newCert
			}
			if tokens.GetToken("token") != wantToken || tokens.GetToken("ctoken") != wantCert {
				t.Fatal("token pair changed unexpectedly")
			}
		})
	}
}

func TestStatsCertReloaderRetriesWithCuratorTokens(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	previousLogger := logger
	logger = log.New(io.Discard, "", 0)
	t.Cleanup(func() { logger = previousLogger })

	oldToken, oldCert, newToken, newCert := "old-token", "old-cert", "new-token", "new-cert"
	var usedTokens []string
	var usedTokensMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/sys/health" {
			fmt.Fprint(w, `{"sealed":false}`)
			return
		}
		usedTokensMu.Lock()
		usedTokens = append(usedTokens, r.Header.Get("X-Vault-Token"))
		usedTokensMu.Unlock()
		if r.Header.Get("X-Vault-Token") != newCert {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"errors":["permission denied"]}`)
			return
		}
		fmt.Fprint(w, `{"data":{"metadata":{"created_time":"unchanged"}}}`)
	}))
	defer server.Close()

	tokens, err := newCursorTokenCache(map[string]any{"tokenptr": &oldToken, "ctokenptr": &oldCert})
	if err != nil {
		t.Fatal(err)
	}
	certs := cache.NewCertCache()
	certBytes := []byte("unchanged")
	certs.Set(tccore.TRCSHHIVEK_CERT, &cache.CertValue{CertBytes: &certBytes, CreatedTime: "unchanged"})
	certs.Set(tccore.TRCSHHIVEK_KEY, &cache.CertValue{CertBytes: &certBytes, CreatedTime: "unchanged"})
	failQuery := true
	queries := 0
	r := &statsCertReloader{
		driverConfig: &config.DriverConfig{CoreConfig: &coreconfig.CoreConfig{
			EnvBasis: "dev", CertCache: certs, Log: logger,
		}},
		pluginConfig: map[string]any{"vaddress": server.URL},
		tokens:       tokens,
		query: func(field string) (*string, error) {
			queries++
			if field == "token" {
				return &newToken, nil
			}
			if failQuery {
				return nil, errors.New("curator unavailable")
			}
			return &newCert, nil
		},
	}
	defer r.close()

	r.check()
	if tokens.GetToken("token") != &oldToken || tokens.GetToken("ctoken") != &oldCert {
		t.Fatal("failed acquisition changed cached tokens")
	}
	failQuery = false
	r.check()
	if tokens.GetToken("token") != &newToken || tokens.GetToken("ctoken") != &newCert {
		t.Fatal("successful acquisition did not replace both tokens")
	}
	r.check()
	usedTokensMu.Lock()
	defer usedTokensMu.Unlock()
	if len(usedTokens) != 4 || usedTokens[0] != oldCert || usedTokens[1] != oldCert ||
		usedTokens[2] != newCert || usedTokens[3] != newCert {
		t.Fatalf("unexpected tokens used by Vault reads: %v", usedTokens)
	}
	if queries != 4 {
		t.Fatalf("got %d curator queries, want 4", queries)
	}
}
