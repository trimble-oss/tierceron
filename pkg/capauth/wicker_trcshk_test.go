//go:build trcshkernel && !trcshkernelz

package capauth

import (
	"errors"
	"testing"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
)

func TestLocalWickerRole(t *testing.T) {
	tokens, err := cache.NewTokenCache("", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := loadKernelWickerRole(&AgentConfigs{}, tokens, "local-role:local-secret"); err != nil {
		t.Fatal(err)
	}
	role := tokens.GetRole("wicker")
	if role == nil || len(*role) != 2 || (*role)[0] != "local-role" || (*role)[1] != "local-secret" {
		t.Fatal("local wicker role was not cached")
	}
}

func TestCacheKernelWickerRole(t *testing.T) {
	if path := agentCursorConfigPath(); path != "super-secrets/Restricted/TrcshCursorK/config" {
		t.Fatalf("unexpected cursor config path: %q", path)
	}
	valid, invalid := "role-id:secret-id", "Pense undefined"
	for _, tc := range []struct {
		name    string
		role    *string
		err     error
		wantErr bool
	}{
		{name: "valid", role: &valid},
		{name: "missing", wantErr: true},
		{name: "invalid", role: &invalid, wantErr: true},
		{name: "query error", err: errors.New("unavailable"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens, err := cache.NewTokenCache("", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			err = cacheKernelWickerRole(tokens, func(key string) (*string, error) {
				if key != "wickerrole" {
					t.Fatalf("unexpected requested field: %s", key)
				}
				return tc.role, tc.err
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected result: %v", err)
			}
			role := tokens.GetRole("wicker")
			if tc.wantErr && role != nil {
				t.Fatal("invalid role was cached")
			}
			if !tc.wantErr && (role == nil || len(*role) != 2 || (*role)[0] != "role-id" || (*role)[1] != "secret-id") {
				t.Fatal("wicker role was not cached")
			}
		})
	}
}
