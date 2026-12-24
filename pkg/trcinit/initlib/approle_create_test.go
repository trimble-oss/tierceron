package initlib

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sys "github.com/trimble-oss/tierceron/pkg/vaulthelper/system"
)

type fakeAppRoleCreator struct {
	roleExists    bool
	recordExists  bool
	missingPolicy string
	writeErr      error
	createdRole   bool
	tokenFiles    []string
	record        map[string]any
}

func (v *fakeAppRoleCreator) AppRoleExists(string) (bool, error) {
	return v.roleExists, nil
}
func (v *fakeAppRoleCreator) AppRoleTokenRecordExists(string) (bool, error) {
	return v.recordExists, nil
}
func (v *fakeAppRoleCreator) PolicyExists(policy string) (bool, error) {
	return policy != v.missingPolicy, nil
}
func (v *fakeAppRoleCreator) CreateNewRole(_ string, options *sys.NewRoleOptions) error {
	if len(options.Policies) != 1 || options.Policies[0] != "wicker" {
		return errors.New("wrong role policies")
	}
	v.createdRole = true
	return nil
}
func (v *fakeAppRoleCreator) GetRoleID(string) (string, string, error) {
	return "role-id", "", nil
}
func (v *fakeAppRoleCreator) GetSecretID(string) (string, error) {
	return "secret-id", nil
}
func (v *fakeAppRoleCreator) CreateTokenFromFile(path string) (string, error) {
	v.tokenFiles = append(v.tokenFiles, filepath.Base(path))
	return "dummy-" + filepath.Base(path), nil
}
func (v *fakeAppRoleCreator) CreateAppRoleTokenRecord(_ string, tokens map[string]any) error {
	v.record = tokens
	return v.writeErr
}

func setupAppRoleDefinitions(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, directory := range []string{"approle_files", "token_files"} {
		if err := os.MkdirAll(filepath.Join("vault_namespaces", "vault", directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"vault_namespaces/vault/approle_files/wicker.yml":               "Approle_Name: wicker\nToken_Permissions:\n  config_token_wickerdev: true\n  config_token_wickerQA: true\n  disabled: false\n",
		"vault_namespaces/vault/token_files/config_token_wickerdev.yml": "policies: [config_wickerdev]\nttl: 8760h\n",
		"vault_namespaces/vault/token_files/config_token_wickerQA.yml":  "policies: [config_wickerQA]\nttl: 8760h\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCreateAppRoleTokenSet(t *testing.T) {
	setupAppRoleDefinitions(t)
	v := &fakeAppRoleCreator{}
	var output bytes.Buffer
	if err := CreateAppRoleTokenSet(v, "vault", "wicker", &output); err != nil {
		t.Fatal(err)
	}
	if !v.createdRole || len(v.tokenFiles) != 2 || len(v.record) != 2 {
		t.Fatalf("unexpected creation: role=%v files=%v record keys=%d", v.createdRole, v.tokenFiles, len(v.record))
	}
	if _, ok := v.record["config_token_wickerdev"]; !ok {
		t.Error("dev token missing from record")
	}
	if _, ok := v.record["config_token_wickerQA"]; !ok {
		t.Error("QA token missing from record")
	}
	if output.String() != "role-id:secret-id\n" {
		t.Fatalf("unexpected credentials output: %q", output.String())
	}
}

func TestCreateAppRoleTokenSetRefusesExistingState(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    fakeAppRoleCreator
	}{
		{"role", fakeAppRoleCreator{roleExists: true}},
		{"record", fakeAppRoleCreator{recordExists: true}},
		{"policy", fakeAppRoleCreator{missingPolicy: "config_wickerdev"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupAppRoleDefinitions(t)
			var output bytes.Buffer
			if err := CreateAppRoleTokenSet(&tc.v, "vault", "wicker", &output); err == nil {
				t.Fatal("expected an error")
			}
			if tc.v.createdRole || len(tc.v.tokenFiles) != 0 {
				t.Fatal("created resources despite failed preflight")
			}
			if output.Len() != 0 {
				t.Fatal("credentials were printed despite failed preflight")
			}
		})
	}
}

func TestCreateAppRoleTokenSetReportsPartialFailure(t *testing.T) {
	setupAppRoleDefinitions(t)
	v := &fakeAppRoleCreator{writeErr: errors.New("write failed")}
	var output bytes.Buffer
	err := CreateAppRoleTokenSet(v, "vault", "wicker", &output)
	if err == nil || !strings.Contains(err.Error(), "newly created tokens may remain active") {
		t.Fatalf("expected partial failure warning, got %v", err)
	}
	if output.Len() != 0 {
		t.Fatal("credentials were printed despite failed token creation")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestCreateAppRoleTokenSetReportsOutputFailure(t *testing.T) {
	setupAppRoleDefinitions(t)
	v := &fakeAppRoleCreator{}
	err := CreateAppRoleTokenSet(v, "vault", "wicker", failingWriter{})
	if err == nil || !errors.Is(err, io.ErrClosedPipe) || !strings.Contains(err.Error(), "generate a new secret ID") {
		t.Fatalf("expected a credentials output error, got %v", err)
	}
}
