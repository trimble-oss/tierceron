package carrierfactory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

func resolveRoleTokens(values map[string]any, fetch func(string, string, string, string, string) (*string, error)) error {
	moso := eUtils.RefMap(values, "mosoroleptr")
	sasa := eUtils.RefMap(values, "sasaroleptr")
	if eUtils.RefLength(moso) == 0 && eUtils.RefLength(sasa) == 0 {
		return nil
	}
	if eUtils.RefLength(moso) == 0 || eUtils.RefLength(sasa) == 0 {
		return errors.New("both moso and sasa roles are required")
	}
	certAddress, ok := values["caddress"].(string)
	if !ok || certAddress == "" {
		return errors.New("missing organization Vault address")
	}
	agentAddress, ok := values["vaddress"].(string)
	if !ok || agentAddress == "" {
		return errors.New("missing agent Vault address")
	}
	env, ok := values["env"].(string)
	if !ok || env == "" {
		return errors.New("missing environment")
	}

	ctoken, err := fetch("moso", *moso, certAddress, env, "config_token_"+env+"_unrestricted")
	if err != nil {
		return fmt.Errorf("retrieve moso token: %w", err)
	}
	if ctoken == nil || *ctoken == "" {
		return errors.New("moso returned an empty token")
	}
	token, err := fetch("sasa", *sasa, agentAddress, env, "config_token_pluginany")
	if err != nil {
		return fmt.Errorf("retrieve sasa token: %w", err)
	}
	if token == nil || *token == "" {
		return errors.New("sasa returned an empty token")
	}
	values["ctokenptr"] = ctoken
	values["tokenptr"] = token
	return nil
}

func fetchRoleToken(roleName, credentials, address, env, tokenName string) (*string, error) {
	info, err := fetchRoleTokenInfo(roleName, credentials, address, env, tokenName)
	if err != nil {
		return nil, err
	}
	return info.Token, nil
}

func fetchRoleTokenInfo(roleName, credentials, address, env, tokenName string) (cache.TokenInfo, error) {
	roleID, secretID, ok := strings.Cut(credentials, ":")
	if !ok || roleID == "" || secretID == "" || strings.Contains(secretID, ":") {
		return cache.TokenInfo{}, errors.New("invalid AppRole credentials")
	}
	addressCopy := strings.Clone(address)
	roleCopy := strings.Clone(credentials)
	tokens, err := cache.NewTokenCache("", nil, &addressCopy)
	if err != nil {
		return cache.TokenInfo{}, err
	}
	if err := tokens.AddRoleStr(roleName, &roleCopy); err != nil {
		return cache.TokenInfo{}, err
	}
	driver := &config.DriverConfig{
		CoreConfig: &coreconfig.CoreConfig{
			TokenCache: tokens,
			CertCache:  cache.NewCertCache(),
			Log:        logger,
		},
		IsShellCommand: true,
	}
	var token *string
	if err := eUtils.AutoAuth(driver, &tokenName, &token, &env, nil, &roleName, false); err != nil {
		return cache.TokenInfo{}, err
	}
	info, ok := tokens.GetTokenInfo(tokenName)
	if !ok || info.Token == nil || !info.ExpirationKnown {
		return cache.TokenInfo{}, errors.New("missing token expiration metadata")
	}
	return info, nil
}

func resolveManagedRoleTokens(values map[string]any) error {
	roleValues := map[string]any{
		"mosoroleptr": values["mosoroleptr"], "sasaroleptr": values["sasaroleptr"],
		"caddress": values["caddress"], "vaddress": values["vaddress"], "env": values["env"],
	}
	fetch := func(ctx context.Context) (map[string]cache.TokenInfo, error) {
		infos := make(map[string]cache.TokenInfo, 2)
		err := resolveRoleTokens(roleValues, func(role, credentials, address, env, tokenName string) (*string, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			info, err := fetchRoleTokenInfo(role, credentials, address, env, tokenName)
			if err != nil {
				return nil, err
			}
			key := "token"
			if role == "moso" {
				key = "ctoken"
			}
			infos[key] = info
			return info.Token, nil
		})
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return infos, nil
	}
	infos, err := fetch(context.Background())
	if err != nil {
		return err
	}
	if len(infos) == 0 {
		return nil
	}
	tokens := cache.NewTokenCacheEmpty()
	if err := tokens.AddTokens(infos); err != nil {
		return err
	}
	reloader, err := cache.NewTokenReloader(tokens, []string{"token", "ctoken"}, 30*time.Second, fetch, func(err error) {
		logger.Printf("Role token refresh failed; retaining current tokens: %v", err)
	})
	if err != nil {
		return err
	}
	values["tokenptr"] = infos["token"].Token
	values["ctokenptr"] = infos["ctoken"].Token
	values["roleTokens"] = tokens
	values["roleTokenReloader"] = reloader
	return nil
}
