package initlib

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	sys "github.com/trimble-oss/tierceron/pkg/vaulthelper/system"
	"gopkg.in/yaml.v2"
)

type appRoleTokenCreator interface {
	AppRoleExists(string) (bool, error)
	PolicyExists(string) (bool, error)
	AppRoleTokenRecordExists(string) (bool, error)
	CreateNewRole(string, *sys.NewRoleOptions) error
	GetRoleID(string) (string, string, error)
	GetSecretID(string) (string, error)
	CreateTokenFromFile(string) (string, error)
	CreateAppRoleTokenRecord(string, map[string]any) error
}

var appRoleNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// CreateAppRoleTokenSet creates a new role and its explicitly configured tokens.
// Operators must serialize creation of the same role: Vault AppRole writes are
// upserts and do not support check-and-set.
func CreateAppRoleTokenSet(v appRoleTokenCreator, namespace, roleName string, output io.Writer) error {
	if namespace != "vault" || !appRoleNamePattern.MatchString(roleName) {
		return errors.New("expected a single valid AppRole name in the vault namespace")
	}
	if output == nil {
		return errors.New("credentials output is required")
	}
	roleConfig, err := ParseApproleYaml(roleName, namespace)
	if err != nil {
		return fmt.Errorf("read AppRole definition: %w", err)
	}
	if roleConfig["Approle_Name"] != roleName {
		return errors.New("AppRole definition name does not match the requested role")
	}
	permissions, ok := roleConfig["Token_Permissions"].(map[any]any)
	if !ok || len(permissions) == 0 {
		return errors.New("AppRole has no configured token permissions")
	}

	names := make([]string, 0, len(permissions))
	for key, value := range permissions {
		name, ok := key.(string)
		enabled, isBool := value.(bool)
		if !ok || !appRoleNamePattern.MatchString(name) || !isBool {
			return errors.New("AppRole token permissions contain an invalid entry")
		}
		if enabled {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return errors.New("AppRole has no enabled tokens")
	}
	sort.Strings(names)

	tokenFiles := make([]string, 0, len(names))
	policies := map[string]bool{roleName: true}
	for _, name := range names {
		tokenFile := filepath.Join("vault_namespaces", namespace, "token_files", name+".yml")
		data, err := os.ReadFile(tokenFile)
		if err != nil {
			return fmt.Errorf("read token definition %s: %w", name, err)
		}
		var definition map[any]any
		if err := yaml.UnmarshalStrict(data, &definition); err != nil {
			return fmt.Errorf("parse token definition %s: %w", name, err)
		}
		tokenPolicies, ok := definition["policies"].([]any)
		if !ok || len(tokenPolicies) == 0 {
			return fmt.Errorf("token definition %s has no policies", name)
		}
		for _, value := range tokenPolicies {
			policy, ok := value.(string)
			if !ok || !appRoleNamePattern.MatchString(policy) {
				return fmt.Errorf("token definition %s has an invalid policy name", name)
			}
			policies[policy] = true
		}
		tokenFiles = append(tokenFiles, tokenFile)
	}

	exists, err := v.AppRoleExists(roleName)
	if err != nil {
		return fmt.Errorf("check AppRole: %w", err)
	}
	if exists {
		return fmt.Errorf("AppRole %s already exists; refusing to replace it", roleName)
	}
	exists, err = v.AppRoleTokenRecordExists(roleName)
	if err != nil {
		return fmt.Errorf("check AppRole token record: %w", err)
	}
	if exists {
		return fmt.Errorf("AppRole token record for %s already exists; refusing to replace it", roleName)
	}
	for policy := range policies {
		exists, err = v.PolicyExists(policy)
		if err != nil {
			return fmt.Errorf("check policy %s: %w", policy, err)
		}
		if !exists {
			return fmt.Errorf("policy %s does not exist; publish policies before creating tokens", policy)
		}
	}

	if err := v.CreateNewRole(roleName, &sys.NewRoleOptions{
		TokenTTL: "10m", TokenMaxTTL: "15m", Policies: []string{roleName},
	}); err != nil {
		return fmt.Errorf("AppRole creation failed or status is unknown; inspect %s before retrying: %w", roleName, err)
	}
	incomplete := func(err error) error {
		return fmt.Errorf("AppRole %s was created but setup is incomplete; inspect it before retrying: %w", roleName, err)
	}
	roleID, _, err := v.GetRoleID(roleName)
	if err != nil {
		return incomplete(fmt.Errorf("get role ID: %w", err))
	}
	if roleID == "" {
		return incomplete(errors.New("Vault returned an empty role ID"))
	}
	secretID, err := v.GetSecretID(roleName)
	if err != nil {
		return incomplete(fmt.Errorf("generate secret ID: %w", err))
	}
	if secretID == "" {
		return incomplete(errors.New("Vault returned an empty secret ID"))
	}

	tokenMap := make(map[string]any, len(names))
	for i, name := range names {
		token, err := v.CreateTokenFromFile(tokenFiles[i])
		if err != nil {
			return incomplete(fmt.Errorf("create token %s; %d previously created tokens may remain active: %w", name, len(tokenMap), err))
		}
		if token == "" {
			return incomplete(fmt.Errorf("create token %s: Vault returned an empty token; %d previously created tokens may remain active", name, len(tokenMap)))
		}
		tokenMap[name] = token
	}
	if err := v.CreateAppRoleTokenRecord(roleName, tokenMap); err != nil {
		return incomplete(fmt.Errorf("write token record; newly created tokens may remain active: %w", err))
	}
	if _, err := fmt.Fprintf(output, "%s:%s\n", roleID, secretID); err != nil {
		return fmt.Errorf("AppRole %s and its tokens were created, but writing credentials failed; generate a new secret ID: %w", roleName, err)
	}
	return nil
}
