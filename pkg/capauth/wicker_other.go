//go:build !trcshkernel || trcshkernelz

package capauth

import (
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/buildopts/cursoropts"
)

func agentCursorConfigPath() string {
	return cursoropts.BuildOptions.GetCursorConfigPath()
}

func loadKernelWickerRole(_ *AgentConfigs, _ *cache.TokenCache, _ string) error {
	return nil
}
