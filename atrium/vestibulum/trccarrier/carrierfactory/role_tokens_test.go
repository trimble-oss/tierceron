package carrierfactory

import (
	"errors"
	"testing"
)

func TestResolveRoleTokens(t *testing.T) {
	moso, sasa := "moso-id:moso-secret", "sasa-id:sasa-secret"
	oldToken, oldCert := "old-plugin", "old-cert"
	newToken, newCert := "new-plugin", "new-cert"
	for _, tc := range []struct {
		name        string
		moso, sasa  *string
		failRole    string
		wantErr     bool
		wantUpdated bool
	}{
		{name: "legacy"},
		{name: "both roles", moso: &moso, sasa: &sasa, wantUpdated: true},
		{name: "missing role", moso: &moso, wantErr: true},
		{name: "moso failed", moso: &moso, sasa: &sasa, failRole: "moso", wantErr: true},
		{name: "sasa failed", moso: &moso, sasa: &sasa, failRole: "sasa", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]any{
				"env": "dev", "caddress": "https://secret.example", "vaddress": "https://agent.example",
				"mosoroleptr": tc.moso, "sasaroleptr": tc.sasa,
				"tokenptr": &oldToken, "ctokenptr": &oldCert,
			}

			err := resolveRoleTokens(values, func(role, credentials, address, env, token string) (*string, error) {
				if env != "dev" {
					t.Fatal("wrong Vault or environment")
				}
				if role == tc.failRole {
					return nil, errors.New("unavailable")
				}
				switch role {
				case "moso":
					if address != "https://secret.example" || credentials != moso || token != "config_token_dev_unrestricted" {
						t.Fatal("wrong moso lookup")
					}
					return &newCert, nil
				case "sasa":
					if address != "https://agent.example" || credentials != sasa || token != "config_token_pluginany" {
						t.Fatal("wrong sasa lookup")
					}
					return &newToken, nil
				default:
					t.Fatalf("unexpected role %q", role)
					return nil, nil
				}
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected error: %v", err)
			}
			wantToken, wantCert := &oldToken, &oldCert
			if tc.wantUpdated {
				wantToken, wantCert = &newToken, &newCert
			}
			if values["tokenptr"] != wantToken || values["ctokenptr"] != wantCert {
				t.Fatal("tokens changed unexpectedly")
			}
		})
	}
}
