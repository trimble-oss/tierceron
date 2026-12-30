package cursorlib

import (
	"errors"
	"testing"
)

func TestRefreshWickerRole(t *testing.T) {
	oldRole, newRole, invalidRole := "old:role", "new:role", "Pense undefined"
	for _, tc := range []struct {
		name    string
		role    *string
		err     error
		wantErr bool
	}{
		{name: "updated", role: &newRole},
		{name: "missing", wantErr: true},
		{name: "invalid", role: &invalidRole, wantErr: true},
		{name: "unavailable", err: errors.New("unavailable"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := map[string]any{"wickerroleptr": &oldRole}
			err := refreshWickerRole(config, func() (*string, error) { return tc.role, tc.err })
			if (err != nil) != tc.wantErr {
				t.Fatalf("unexpected refresh error: %v", err)
			}

			got := config["wickerroleptr"].(*string)
			if tc.wantErr && got != &oldRole {
				t.Fatal("failed refresh replaced the cached role")
			}
			if !tc.wantErr && got != &newRole {
				t.Fatal("refresh did not replace the cached role")
			}
		})
	}
}
