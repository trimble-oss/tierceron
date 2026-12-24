package kv

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hashicorp/vault/api"
)

func TestTokenExpiration(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		expiration time.Time
		wantErr    bool
	}{
		{name: "expiring", body: `{"data":{"expire_time":"2030-01-02T03:04:05Z"}}`, expiration: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)},
		{name: "non-expiring", body: `{"data":{"expire_time":null}}`},
		{name: "missing", body: `{"data":{}}`, wantErr: true},
		{name: "malformed", body: `{"data":{"expire_time":"bad"}}`, wantErr: true},
		{name: "empty", body: `{"data":{"expire_time":""}}`, wantErr: true},
		{name: "denied", status: http.StatusForbidden, body: `{"errors":["permission denied"]}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/auth/token/lookup-self" || r.Header.Get("X-Vault-Token") != "test-token" {
					t.Error("unexpected lookup request")
				}
				w.Header().Set("Content-Type", "application/json")
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				fmt.Fprint(w, tt.body)
			}))
			defer server.Close()
			client, err := api.NewClient(&api.Config{Address: server.URL, HttpClient: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			client.SetToken("test-token")
			expiration, err := (&Modifier{client: client}).TokenExpiration()
			if (err != nil) != tt.wantErr || !expiration.Equal(tt.expiration) {
				t.Fatalf("got expiration %v, error %v", expiration, err)
			}
		})
	}
}
