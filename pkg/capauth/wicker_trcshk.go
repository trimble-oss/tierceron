//go:build trcshkernel && !trcshkernelz

package capauth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/buildopts/cursoropts"
)

func agentCursorConfigPath() string {
	return cursoropts.CursorKConfigPath
}

func loadKernelWickerRole(agent *AgentConfigs, tokens *cache.TokenCache, role string) error {
	if role != "" {
		return storeKernelWickerRole(tokens, &role)
	}
	return cacheKernelWickerRole(tokens, agent.RetryingPenseFeatherQuery)
}

func cacheKernelWickerRole(tokens *cache.TokenCache, query func(string) (*string, error)) error {
	role, err := query("wickerrole")
	if err != nil {
		return fmt.Errorf("retrieve wicker role: %w", err)
	}
	return storeKernelWickerRole(tokens, role)
}

func storeKernelWickerRole(tokens *cache.TokenCache, role *string) error {
	if role == nil {
		return errors.New("missing wicker role")
	}
	roleID, secretID, ok := strings.Cut(*role, ":")
	if !ok || roleID == "" || secretID == "" || strings.Contains(secretID, ":") {
		return errors.New("invalid wicker role")
	}
	if err := tokens.AddRoleStr("wicker", role); err != nil {
		return fmt.Errorf("cache wicker role: %w", err)
	}
	return nil
}
