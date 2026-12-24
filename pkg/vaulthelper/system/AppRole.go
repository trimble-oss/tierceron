package system

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hashicorp/vault/api"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memonly"
)

// NewRoleOptions is used to create a new approle
type NewRoleOptions struct {
	BindSecretID         bool     `json:"bind_secret_id,omitempty"`
	SecretIDBoundCIDRs   []string `json:"secret_id_bound_cidrs,omitempty"`
	TokenBoundCIDRs      []string `json:"token_bound_cidrs,omitempty"`
	Policies             []string `json:"policies"`
	SecretIDTTL          string   `json:"secret_id_num_uses,omitempty"`
	TokenNumUses         int      `json:"token_num_uses,omitempty"`
	TokenTTL             string   `json:"token_ttl,omitempty"`
	TokenMaxTTL          string   `json:"token_max_ttl,omitempty"`
	Period               string   `json:"period,omitempty"`
	EnableLocalSecretIDs string   `json:"enable_local_secret_ids,omitempty"`
}

// YamlNewTokenRoleOptions is used to create a new approle
type YamlNewTokenRoleOptions struct {
	RoleName        string   `yaml:"role_name,omitempty"`
	TokenBoundCIDRs []string `yaml:"token_bound_cidrs,omitempty"`
}

// NewTokenRoleOptions is used to create a new approle
type NewTokenRoleOptions struct {
	RoleName             string   `json:"role_name,omitempty"`
	AllowedPolicies      []string `json:"allowed_policies,omitempty"`
	DisallowedPolicies   []string `json:"disallowed_policies,omitempty"`
	Orphan               bool     `json:"orphan,omitempty"`
	Renewable            bool     `json:"renewable,omitempty"`
	PathSuffix           string   `json:"path_suffix,omitempty"`
	AllowedEntityAliases []string `json:"allowed_entity_aliases,omitempty"`
	TokenBoundCIDRs      []string `json:"token_bound_cidrs,omitempty"`
	TokenExplicitMaxTTL  int      `json:"token_explicit_max_ttl,omitempty"`
	TokenNoDefaultPolicy bool     `json:"token_no_default_policy,omitempty"`
	TokenNumUses         int      `json:"token_num_uses,omitempty"`
	TokenPeriod          int      `json:"token_period,omitempty"`
	TokenType            string   `json:"token_type,omitempty"`
}

// EnableAppRole enables the app role auth method and returns any errors
func (v *Vault) EnableAppRole() error {
	sys := v.client.Sys()
	err := sys.EnableAuthWithOptions("approle", &api.EnableAuthOptions{
		Type:        "approle",
		Description: "Auth endpoint for vault config",
		Config: api.AuthConfigInput{
			DefaultLeaseTTL: "10m",
			MaxLeaseTTL:     "15m",
		},
	})
	return err
}

// CreateNewRole creates a new role with given options
func (v *Vault) CreateNewRole(roleName string, options *NewRoleOptions) error {
	r := v.client.NewRequest("POST", fmt.Sprintf("/v1/auth/approle/role/%s", roleName))
	if err := r.SetJSONBody(options); err != nil {
		return err
	}

	response, err := v.client.RawRequest(r)

	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	return err
}

// AppRoleExists checks whether an AppRole is already configured.
func (v *Vault) AppRoleExists(roleName string) (bool, error) {
	secret, err := v.client.Logical().Read("auth/approle/role/" + roleName)
	if err != nil {
		return false, err
	}
	return secret != nil, nil
}

// PolicyExists checks whether an ACL policy is present.
func (v *Vault) PolicyExists(policyName string) (bool, error) {
	policy, err := v.client.Sys().GetPolicy(policyName)
	if err != nil {
		return false, err
	}
	return policy != "", nil
}

// AppRoleTokenRecordExists checks KV-v2 metadata, including deleted versions.
func (v *Vault) AppRoleTokenRecordExists(roleName string) (bool, error) {
	secret, err := v.client.Logical().Read("super-secrets/metadata/" + roleName + "/tokens")
	if err != nil {
		return false, err
	}
	return secret != nil, nil
}

// CreateAppRoleTokenRecord writes only if the KV-v2 record has never existed.
func (v *Vault) CreateAppRoleTokenRecord(roleName string, tokens map[string]any) error {
	_, err := v.client.Logical().Write("super-secrets/data/"+roleName+"/tokens", map[string]any{
		"data":    tokens,
		"options": map[string]any{"cas": 0},
	})
	return err
}

// DeleteRole deletes role with given role name
func (v *Vault) DeleteRole(roleName string) (*api.Response, error) {
	r := v.client.NewRequest("DELETE", fmt.Sprintf("/v1/auth/approle/role/%s", roleName))

	response, err := v.client.RawRequest(r)
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	return response, err
}

// CreateNewTokenCidrRole creates a new token cidr only role with given cidr options.
func (v *Vault) CreateNewTokenCidrRole(options *YamlNewTokenRoleOptions) error {
	rolePath := fmt.Sprintf("/v1/auth/token/roles/%s", options.RoleName)
	r := v.client.NewRequest("POST", rolePath)
	limitedTokenRole := NewTokenRoleOptions{}
	limitedTokenRole.TokenBoundCIDRs = options.TokenBoundCIDRs

	if err := r.SetJSONBody(options); err != nil {
		return err
	}

	response, err := v.client.RawRequest(r)

	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	return err
}

// GetRoleID checks for the given role name and returns the coresponding id if it exists
func (v *Vault) GetRoleID(roleName string) (string, string, error) {
	r := v.client.NewRequest("GET", fmt.Sprintf("/v1/auth/approle/role/%s/role-id", roleName))
	response, err := v.client.RawRequest(r)

	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}

	if err != nil {
		return "", "", err
	}

	var jsonData map[string]any
	if err = response.DecodeJSON(&jsonData); err != nil {
		return "", "", err
	}

	if raw, ok := jsonData["data"].(map[string]any); ok {
		if roleID, ok := raw["role_id"].(string); ok {
			return roleID, string(jsonData["lease_duration"].(json.Number)), nil
		}
		return "", "", fmt.Errorf("error parsing response for key 'data.id'")
	}

	return "", "", fmt.Errorf("error parsing resonse for key 'data'")
}

// GetSecretID checks the vault for the secret ID corresponding to the role name
func (v *Vault) GetSecretID(roleName string) (string, error) {
	r := v.client.NewRequest("POST", fmt.Sprintf("/v1/auth/approle/role/%s/secret-id", roleName))
	response, err := v.client.RawRequest(r)

	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}

	if err != nil {
		return "", err
	}
	if memonly.IsMemonly() {
		if response == nil || response.Body == nil {
			return "", errors.New("missing AppRole secret ID response body")
		}
		return readLockedCredential(response.Body, "data", "secret_id")
	}

	var jsonData map[string]any
	if err = response.DecodeJSON(&jsonData); err != nil {
		return "", err
	}

	if raw, ok := jsonData["data"].(map[string]any); ok {
		if secretID, ok := raw["secret_id"].(string); ok {
			return secretID, nil
		}
		return "", fmt.Errorf("error parsing response for key 'data.secret_id'")
	}

	return "", fmt.Errorf("error parsing resonse for key 'data'")
}

// GetListApproles lists available approles
func (v *Vault) GetListApproles() (string, error) {
	r := v.client.NewRequest("LIST", "/v1/auth/approle/role")
	response, err := v.client.RawRequest(r)

	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}

	if err != nil {
		return "", err
	}

	var jsonData map[string]any
	if err = response.DecodeJSON(&jsonData); err != nil {
		return "", err
	}

	return "", fmt.Errorf("error parsing resonse for key 'data'")
}

// AppRoleLogin logs into Vault with an AppRole. In memonly builds it encodes
// the request and parses successful responses in locked application buffers.
func (v *Vault) AppRoleLogin(roleID string, secretID string) (*string, error) {
	if memonly.IsMemonly() {
		return v.lockedAppRoleLogin(roleID, secretID)
	}
	r := v.client.NewRequest("POST", "/v1/auth/approle/login")

	payload := map[string]any{
		"role_id":   roleID,
		"secret_id": secretID,
	}

	if err := r.SetJSONBody(payload); err != nil {
		return nil, err
	}

	response, err := v.client.RawRequest(r)
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}

	if err != nil {
		return nil, err
	}

	var jsonData map[string]any

	if err = response.DecodeJSON(&jsonData); err != nil {
		return nil, err
	}

	if authData, ok := jsonData["auth"].(map[string]any); ok {
		if token, ok := authData["client_token"].(string); ok {
			return &token, nil
		}
		return nil, fmt.Errorf("error parsing response for key 'auth.client_token'")
	}

	return nil, fmt.Errorf("error parsing response for key 'auth'")
}
