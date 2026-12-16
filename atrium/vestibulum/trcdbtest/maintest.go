package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	"github.com/trimble-oss/tierceron-core/v2/flow"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	coreutil "github.com/trimble-oss/tierceron-core/v2/util"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/kernelopts"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memonly"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron/atrium/buildopts/flowcoreopts"
	"github.com/trimble-oss/tierceron/atrium/buildopts/flowopts"
	"github.com/trimble-oss/tierceron/atrium/buildopts/testopts"
	testoptsloader "github.com/trimble-oss/tierceron/atrium/buildopts/testopts"
	trcflow "github.com/trimble-oss/tierceron/atrium/vestibulum/trcflow/flumen"
	"github.com/trimble-oss/tierceron/buildopts"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
	"github.com/trimble-oss/tierceron/buildopts/deployopts"
	"github.com/trimble-oss/tierceron/buildopts/harbingeropts"
	"github.com/trimble-oss/tierceron/buildopts/tcopts"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
)

func IsSupportedFlow(flow string) bool {
	return flow != "" && (flow == flowcore.TierceronControllerFlow.FlowName() || flow == flowcore.ArgosSociiFlow.FlowName() || flow == flowcore.DataFlowStatConfigurationsFlow.FlowName())
}

// This executable automates the creation of seed files from template file(s).
// New seed files are written (or overwrite current seed files) to the specified directory.
func main() {
	// Supported build flags:

	buildopts.NewOptionsBuilder(buildopts.LoadOptions())
	coreopts.NewOptionsBuilder(coreopts.LoadOptions())
	deployopts.NewOptionsBuilder(deployopts.LoadOptions())
	flowcoreopts.NewOptionsBuilder(flowcoreopts.LoadOptions())
	flowopts.NewOptionsBuilder(flowopts.LoadOptions())
	harbingeropts.NewOptionsBuilder(harbingeropts.LoadOptions())
	tcopts.NewOptionsBuilder(tcopts.LoadOptions())
	testopts.NewOptionsBuilder(testoptsloader.LoadOptions())
	kernelopts.NewOptionsBuilder(kernelopts.LoadOptions())
	//	xencryptopts.NewOptionsBuilder(xencryptopts.LoadOptions())
	// saltyopts.NewOptionsBuilder(saltyopts.LoadOptions())
	// cursoropts.NewOptionsBuilder(cursoropts.LoadOptions())

	//    insecure harbinger tc testrunner ( mysql, testflow -- auto registration -- warning do not use!)
	logFilePtr := flag.String("log", "./trcdbplugin.log", "Output path for log file")
	tokenPtr := flag.String("token", "", "Vault access Token")
	flag.Parse()

	f, err := os.OpenFile(*logFilePtr, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	logger := log.New(f, "[trcdbplugin]", log.LstdFlags)
	eUtils.CheckError(&coreconfig.CoreConfig{ExitOnFailure: true, Log: logger}, err, true)

	pluginConfig := testopts.BuildOptions.GetTestConfig(tokenPtr, false)
	pluginConfig["address"] = os.Getenv("VAULT_ADDR")
	pluginConfig["vaddress"] = os.Getenv("VAULT_ADDR")
	pluginConfig["caddress"] = os.Getenv("VAULT_ADDR")
	pluginConfig["kernelId"] = "-1" // Non-hive runs in -1
	if eUtils.RefLength(tokenPtr) > 0 {
		pluginConfig["tokenptr"] = tokenPtr
		pluginConfig["ctokenptr"] = tokenPtr
	} else {
		pluginConfig["tokenptr"] = os.Getenv("VAULT_TOKEN")
		pluginConfig["ctokenptr"] = pluginConfig["tokenptr"]
	}
	pluginConfig["env"] = "dev"
	pluginConfig["insecure"] = true

	if memonly.IsMemonly() {
		for key, value := range pluginConfig {
			if valueSlice, isValueSlice := value.([]string); isValueSlice {
				for i := range valueSlice {
					if err := memprotectopts.MemProtect(nil, &valueSlice[i]); err != nil {
						logger.Print(err)
						return
					}
				}
			} else if valueString, isValueString := value.(string); isValueString {
				if err := memprotectopts.MemProtect(nil, &valueString); err != nil {
					logger.Print(err)
					return
				}
				pluginConfig[key] = valueString
			}
		}
	}
	ttdi_receiver := make(chan *tccore.TTDINode)
	flowMachineInitContext := flowcore.FlowMachineInitContext{
		FlowMachineInterfaceConfigs: map[string]any{},
		GetDatabaseName:             coreopts.BuildOptions.GetDatabaseName,
		GetIdColumnType:             flowcoreopts.BuildOptions.GetIdColumnType,
		TableGrantNotify:            harbingeropts.BuildOptions.TableGrantNotify,
		GetTableFlows: func() []flowcore.FlowDefinition {
			tableFlows := []flowcore.FlowDefinition{}
			for _, template := range pluginConfig["templatePath"].([]string) {
				flowSource, service, _, tableTemplateName := coreutil.GetProjectService("", "trc_templates", template)
				tableName := coreutil.GetTemplateFileName(tableTemplateName, service)
				tableFlows = append(tableFlows, flowcore.FlowDefinition{
					FlowHeader: flowcore.FlowHeaderType{
						Name:      flowcore.FlowNameType(tableName),
						Source:    flowSource,
						Instances: "*",
					},
					FlowTemplatePath: template,
				})
			}
			return tableFlows
		},
		GetBusinessFlows:    flowopts.BuildOptions.GetAdditionalFlows,
		IsSupportedFlow:     IsSupportedFlow,
		GetTestFlows:        testopts.BuildOptions.GetAdditionalTestFlows,
		GetTestFlowsByState: flowopts.BuildOptions.GetAdditionalFlowsByState,
		FlowController:      flowopts.BuildOptions.ProcessFlowController,
		TestFlowController:  testopts.BuildOptions.ProcessTestFlowController,
		DfsChan:             &ttdi_receiver,
	}
	currentTokenName := fmt.Sprintf("config_token_%s_unrestricted", pluginConfig["env"])
	tokenCache, err := cache.NewTokenCache(currentTokenName, eUtils.RefMap(pluginConfig, "tokenptr"), eUtils.RefMap(pluginConfig, "vaddress"))
	if err != nil {
		logger.Print(err)
		return
	}

	driverConfig, err := eUtils.InitDriverConfigForPlugin(pluginConfig, tokenCache, currentTokenName, logger)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing driver config: %v\n", err)
		os.Exit(1)
	}

	go func() {
		tfmContext, err := trcflow.BootFlowMachine(&flowMachineInitContext, driverConfig, pluginConfig, logger)
		if err != nil || tfmContext == nil {
			driverConfig.CoreConfig.Log.Printf("Error initializing flow machine: %v\n", err)
			return
		}
		tfmContext.(flow.FlowMachineContext).SetFlowIDs()
	}()
	wait := make(chan bool)
	<-wait
}
