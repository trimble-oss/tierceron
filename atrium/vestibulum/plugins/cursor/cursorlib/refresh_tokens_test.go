package cursorlib

import (
	"errors"
	"testing"
)

func TestRefreshCuratorTokens(t *testing.T) {
	oldToken, oldCert, newToken, newCert := "old-token", "old-cert", "new-token", "new-cert"
	for _, tc := range []struct {
		name    string
		fail    bool
		wantErr bool
	}{
		{name: "refreshed"},
		{name: "missing certification token", fail: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := map[string]any{"tokenptr": &oldToken, "ctokenptr": &oldCert}
			err := refreshCuratorTokens(config, func(field string) (*string, error) {
				switch field {
				case "token":
					return &newToken, nil
				case "ctoken":
					if tc.fail {
						return nil, errors.New("unavailable")
					}

					return &newCert, nil
				default:
					t.Fatalf("unexpected field %q", field)
					return nil, nil
				}
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected error: %v", err)
			}
			wantToken, wantCert := &oldToken, &oldCert
			if !tc.wantErr {
				wantToken, wantCert = &newToken, &newCert
			}
			if config["tokenptr"] != wantToken || config["ctokenptr"] != wantCert {
				t.Fatal("cached credentials changed unexpectedly")
			}
		})
	}
}
