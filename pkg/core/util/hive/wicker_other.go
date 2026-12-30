//go:build !trcshkernel || trcshkernelz

package hive

import (
	"log"

	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

func trcdbWickerBootstrap(_ string, _ *config.DriverConfig) (*config.DriverConfig, bool, error) {
	return nil, false, nil
}

func registerTrcdbWickerDriver(_ *config.DriverConfig) {}

func refreshDynamicWickerTokens(_ *log.Logger) {}

func notifyDynamicWickerTokens() {}
