//go:build trcshkernel && !trcshkernelz

package hive

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

var (
	trcdbWickerDriver        atomic.Pointer[config.DriverConfig]
	trcdbWickerNotifications = make(chan struct{}, 1)
	trcdbWickerWorker        sync.Once
)

func trcdbWickerBootstrap(service string, driver *config.DriverConfig) (*config.DriverConfig, bool, error) {
	boot, usesWicker, err := acquireTrcdbWickerBootstrap(service, driver)
	if usesWicker && err == nil {
		registerTrcdbWickerDriver(boot)
	}
	return boot, usesWicker, err
}

func acquireTrcdbWickerBootstrap(service string, driver *config.DriverConfig) (*config.DriverConfig, bool, error) {
	if service != "trcdb" {
		return nil, false, nil
	}
	if driver == nil || driver.CoreConfig == nil || driver.CoreConfig.TokenCache == nil {
		return nil, true, errors.New("missing kernel configuration")
	}
	core := driver.CoreConfig
	if core.EnvBasis == "" || core.TokenCache.VaultAddressPtr == nil || *core.TokenCache.VaultAddressPtr == "" {
		return nil, true, errors.New("missing kernel environment or Vault address")
	}
	role := core.TokenCache.GetRole("wicker")
	if role == nil || len(*role) != 2 || (*role)[0] == "" || (*role)[1] == "" {
		return nil, true, errors.New("missing wicker role")
	}
	address := strings.Clone(*core.TokenCache.VaultAddressPtr)
	tokens, err := cache.NewTokenCache("", nil, &address)
	if err != nil {
		return nil, true, err
	}
	roleCopy := []string{strings.Clone((*role)[0]), strings.Clone((*role)[1])}
	if err := tokens.AddRole("wicker", &roleCopy); err != nil {
		return nil, true, err
	}
	boot := &config.DriverConfig{
		CoreConfig: &coreconfig.CoreConfig{
			TokenCache: tokens,
			CertCache:  cache.NewCertCache(),
			Regions:    core.Regions,
			Insecure:   core.Insecure,
			Log:        core.Log,
			Env:        core.EnvBasis,
			EnvBasis:   core.EnvBasis,
		},
		IsShellCommand: true,
	}
	tokenName, roleName, env := "config_token_wickerany", "wicker", core.EnvBasis
	var token *string
	if err := eUtils.AutoAuth(boot, &tokenName, &token, &env, nil, &roleName, false); err != nil {
		return nil, true, fmt.Errorf("authenticate wicker: %w", err)
	}
	if token == nil || *token == "" {
		return nil, true, errors.New("wicker returned an empty token")
	}
	alias := fmt.Sprintf("config_token_%s_unrestricted", env)
	info, ok := tokens.GetTokenInfo(tokenName)
	if !ok || !info.ExpirationKnown {
		return nil, true, errors.New("missing wicker token expiration")
	}
	if err := tokens.AddTokens(map[string]cache.TokenInfo{alias: info}); err != nil {
		return nil, true, err
	}
	boot.CoreConfig.CurrentTokenNamePtr = &alias
	return boot, true, nil
}

func registerTrcdbWickerDriver(driver *config.DriverConfig) {
	trcdbWickerDriver.Store(driver)
	trcdbWickerWorker.Do(func() {
		go func() {
			for range trcdbWickerNotifications {
				current := trcdbWickerDriver.Load()
				if current != nil {
					refreshDynamicWickerTokens(current.CoreConfig.Log)
				}
			}
		}()
	})
}

func notifyDynamicWickerTokens() {
	select {
	case trcdbWickerNotifications <- struct{}{}:
	default:
	}
}

func refreshDynamicWickerTokens(logger *log.Logger) {
	driver := trcdbWickerDriver.Load()
	if driver == nil {
		return
	}
	refreshed, err := refreshExpiredWickerTokens(driver, time.Now())
	if err != nil {
		logger.Printf("Wicker token refresh failed; retaining cached token: %v", err)
	} else if refreshed {
		logger.Println("Refreshed expired wicker token in Trcdb cache")
	}
}

func refreshExpiredWickerTokens(driver *config.DriverConfig, now time.Time) (bool, error) {
	if driver == nil || driver.CoreConfig == nil || driver.CoreConfig.TokenCache == nil {
		return false, errors.New("missing Trcdb wicker token cache")
	}
	const tokenName = "config_token_wickerany"
	tokens := driver.CoreConfig.TokenCache
	old, ok := tokens.GetTokenInfo(tokenName)
	if !ok || old.Token == nil || !old.ExpirationKnown {
		return false, errors.New("missing wicker token expiration")
	}
	if old.ExpiresAt.IsZero() || now.Before(old.ExpiresAt) {
		return false, nil
	}

	replacement, _, err := acquireTrcdbWickerBootstrap("trcdb", driver)
	if err != nil {
		return false, err
	}
	info, ok := replacement.CoreConfig.TokenCache.GetTokenInfo(tokenName)
	if !ok || info.Token == nil || *info.Token == "" || !info.ExpirationKnown ||
		(!info.ExpiresAt.IsZero() && !time.Now().Before(info.ExpiresAt)) {
		return false, errors.New("wicker returned an expired or invalid token")
	}
	current, ok := tokens.GetTokenInfo(tokenName)
	if !ok || current.Token != old.Token || !current.ExpirationKnown || !current.ExpiresAt.Equal(old.ExpiresAt) {
		return false, nil
	}
	alias := fmt.Sprintf("config_token_%s_unrestricted", driver.CoreConfig.EnvBasis)
	if err := tokens.AddTokens(map[string]cache.TokenInfo{tokenName: info, alias: info}); err != nil {
		return false, err
	}
	return true, nil
}
