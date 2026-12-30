package carrierfactory

import (
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/vault/sdk/framework"
	"github.com/hashicorp/vault/sdk/logical"
	corecoreopts "github.com/trimble-oss/tierceron-core/v2/buildopts/coreopts"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
)

func TestTrcCreateRoleCredentials(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	oldOptions, oldCoreOptions := coreopts.BuildOptions, corecoreopts.BuildOptions
	coreopts.NewOptionsBuilder(coreopts.LoadOptions())
	t.Cleanup(func() {
		coreopts.BuildOptions, corecoreopts.BuildOptions = oldOptions, oldCoreOptions
	})
	role := strings.Repeat("a", 36) + ":" + strings.Repeat("b", 36)
	var rotated, denied atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/sys/health":
			fmt.Fprint(w, `{"sealed":false}`)
		case "/v1/auth/approle/login":
			if denied.Load() {
				http.Error(w, "authentication denied", http.StatusForbidden)
				return
			}
			fmt.Fprint(w, `{"auth":{"client_token":"fake-role-token"}}`)
		case "/v1/super-secrets/data/moso/tokens":
			token := "cert-token"
			if rotated.Load() {
				token = "new-cert-token"
			}
			fmt.Fprintf(w, `{"data":{"data":{"config_token_dev_unrestricted":%q}}}`, token)
		case "/v1/super-secrets/data/sasa/tokens":
			token := "plugin-token"
			if rotated.Load() {
				token = "new-plugin-token"
			}
			fmt.Fprintf(w, `{"data":{"data":{"config_token_pluginany":%q}}}`, token)
		case "/v1/auth/token/lookup-self":
			fmt.Fprint(w, `{"data":{"expire_time":"2030-01-02T03:04:05Z"}}`)
		case "/v1/super-secrets/data/pub/tokens":
			fmt.Fprint(w, `{"data":{"data":{"vault_pub_token_dev":"pub-token"}}}`)
		case "/v1/super-secrets/data/bamboo/tokens":
			fmt.Fprint(w, `{"data":{"data":{"config_token_dev":"bamboo-token"}}}`)
		default:
			t.Errorf("unexpected Vault path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	certPath := filepath.Join(t.TempDir(), "server.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(certPath, cert, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", certPath)
	oldLogger, oldChan := logger, tokenEnvChan
	logger = log.New(io.Discard, "", 0)
	tokenEnvChan = make(chan map[string]any, 1)
	t.Cleanup(func() { logger, tokenEnvChan = oldLogger, oldChan })

	fields := map[string]any{
		"vaddress": server.URL, "caddress": server.URL,
		"mosorole": role, "sasarole": role,
		"configrole": role, "pubrole": role, "wickerrole": role,
		"kubeconfig": "kube-config",
	}
	schema := make(map[string]*framework.FieldSchema, len(fields))
	for key := range fields {
		schema[key] = &framework.FieldSchema{Type: framework.TypeString}
	}
	storage := &logical.InmemStorage{}
	req := &logical.Request{Path: "dev", Data: fields, Storage: storage}
	if _, err := TrcCreate(context.Background(), req, &framework.FieldData{Raw: fields, Schema: schema}); err != nil {
		t.Fatal(err)
	}
	config := <-tokenEnvChan
	if token := config["tokenptr"].(*string); *token != "plugin-token" {
		t.Fatal("plugin token was not resolved")
	}
	if token := config["ctokenptr"].(*string); *token != "cert-token" {
		t.Fatal("certification token was not resolved")
	}
	tokens, ok := config["roleTokens"].(*cache.TokenCache)
	if !ok {
		t.Fatal("role token cache is missing")
	}
	for _, key := range []string{"token", "ctoken"} {
		info, ok := tokens.GetTokenInfo(key)
		if !ok || !info.ExpirationKnown || info.ExpiresAt.IsZero() || info.Token != config[key+"ptr"].(*string) {
			t.Fatalf("%s expiration was not retained with its token", key)
		}
	}
	entry, err := storage.Get(context.Background(), "dev")
	if err != nil || entry == nil {
		t.Fatalf("stored record missing: %v", err)
	}
	var persisted map[string]any
	if err := entry.DecodeJSON(&persisted); err != nil {
		t.Fatal(err)
	}
	if _, ok := persisted["token"]; ok {
		t.Fatal("resolved token should not be persisted in curator")
	}
	if _, ok := persisted["ctoken"]; ok {
		t.Fatal("resolved certification token should not be persisted in curator")
	}
	coreopts.BuildOptions.GetSupportedEndpoints = func(bool) [][]string {
		return [][]string{{"127.0.0.1"}}
	}
	rotated.Store(true)
	updated, err := parseCarrierEnvRecord(entry, &framework.FieldData{Raw: fields, Schema: schema}, map[string]any{"env": "dev"})
	if err != nil {
		t.Fatalf("refresh existing role credentials: %v", err)
	}
	if token := updated["tokenptr"].(*string); *token != "new-plugin-token" {
		t.Fatal("refresh did not resolve plugin token")
	}
	if token := updated["ctokenptr"].(*string); *token != "new-cert-token" {
		t.Fatal("refresh did not resolve certification token")
	}
	denied.Store(true)
	failedStorage := &logical.InmemStorage{}
	failedReq := &logical.Request{Path: "dev", Data: fields, Storage: failedStorage}
	if _, err := TrcCreate(context.Background(), failedReq, &framework.FieldData{Raw: fields, Schema: schema}); err == nil {
		t.Fatal("invalid role authentication was accepted")
	}
	if entry, err := failedStorage.Get(context.Background(), "dev"); err != nil || entry != nil {
		t.Fatalf("failed authentication wrote a configuration: %v", err)
	}
}
