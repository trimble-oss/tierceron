package system

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/vault/api"
)

func TestCreateAppRoleTokenRecordUsesCAS(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPut || r.URL.Path != "/v1/super-secrets/data/wicker/tokens" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Data    map[string]string `json:"data"`
			Options struct {
				CAS *int `json:"cas"`
			} `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Options.CAS == nil || *body.Options.CAS != 0 || body.Data["config_token_wickerdev"] != "dummy-value" {
			t.Error("expected token data and create-only CAS")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	config := api.DefaultConfig()
	config.Address = server.URL
	client, err := api.NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	v := &Vault{client: client}
	if err := v.CreateAppRoleTokenRecord("wicker", map[string]any{"config_token_wickerdev": "dummy-value"}); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("got %d requests, want one", requests)
	}
}
