// Package hcore implements the shared Fenestra plugin lifecycle and chat commands.
package hcore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/plugincoreopts"

	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	"github.com/trimble-oss/tierceron-nute-core/mashupsdk"
	"github.com/trimble-oss/tierceron/atrium/vestibulum/hive/plugins/trcfenestra/spirals/data"
)

var (
	configContext *tccore.ConfigContext
	pluginNameVar string
	sender        chan error
	serverAddr    *string // another way to do this...
	dfstat        *tccore.TTDINode
	viewMu        sync.Mutex
	viewCmd       *exec.Cmd
)

var DetailedElements []*mashupsdk.MashupDetailedElement

const (
	HELLO_CERT  = tccore.TRCSHHIVEK_CERT
	HELLO_KEY   = tccore.TRCSHHIVEK_KEY
	COMMON_PATH = "config"
)

const (
	FENESTRA_START = iota
	FENESTRA_QUERY
)

func templateIfy(configKey string) string {
	if strings.Contains(HELLO_CERT, ".crt") || strings.Contains(HELLO_CERT, ".key") {
		return fmt.Sprintf("Common/%s.mf.tmpl", string(configKey[2]))
	} else {
		commonBasis := strings.Split(configKey, ".")[1]
		return commonBasis[1:]
	}
}

func receiverFenestra(receive_chan chan tccore.KernelCmd) {
	for {
		event := <-receive_chan
		switch {
		case event.Command == tccore.PLUGIN_EVENT_START:
			go configContext.Start(event.PluginName)
		case event.Command == tccore.PLUGIN_EVENT_STOP:
			go stop()
			if sender != nil {
				sender <- errors.New("fenestra shutting down")
			}
			return
		case event.Command == tccore.PLUGIN_EVENT_STATUS:
			// TODO
		case event.Command == FENESTRA_QUERY:

		default:
			// TODO
		}
	}
}

func chatReceiver(chatReceiverChan chan *tccore.ChatMsg) {
	for {
		event := <-chatReceiverChan
		switch {
		case event == nil:
			continue
		case event.Name != nil && *event.Name == "SHUTDOWN":
			viewMu.Lock()
			if viewCmd != nil {
				viewCmd.Process.Kill()
			}
			viewMu.Unlock()
			if configContext != nil {
				configContext.Log.Println("fenestra shutting down message receiver")
			}
			return
		case event.ChatId != nil && *event.ChatId == "tf" && event.Response == nil:
			response := "Opening Fenestra's g3n environment spirals (dev, QA)."
			args, valid := event.HookResponse.([]string)
			if (event.HookResponse != nil && !valid) || len(args) != 0 {
				response = "Usage: tf"
			} else {
				viewMu.Lock()
				if viewCmd != nil {
					response = "Fenestra environment spirals are already open."
				} else {
					executable := "fenestra"
					if configContext.Config != nil {
						if path, ok := (*configContext.Config)["fenestra_path"].(string); ok && path != "" {
							executable = path
						}
					}
					cmd := exec.Command(executable, "-environments")
					if configContext.Log != nil {
						cmd.Stdout = configContext.Log.Writer()
						cmd.Stderr = configContext.Log.Writer()
					}
					if err := cmd.Start(); err != nil {
						response = fmt.Sprintf("tf: unable to open Fenestra: %v", err)
					} else {
						viewCmd = cmd
						go func() {
							err := cmd.Wait()
							viewMu.Lock()
							viewCmd = nil
							viewMu.Unlock()
							if err != nil && configContext.Log != nil {
								configContext.Log.Printf("Fenestra view exited: %v", err)
							}
						}()
					}
				}
				viewMu.Unlock()
			}
			if configContext.ChatSenderChan != nil && *configContext.ChatSenderChan != nil {
				pluginName := "fenestra"
				*configContext.ChatSenderChan <- &tccore.ChatMsg{
					Name:      &pluginName,
					Query:     &[]string{"trcsh"},
					ChatId:    event.ChatId,
					RoutingId: event.RoutingId,
					Response:  &response,
				}
			}
		default:
			if configContext != nil {
				configContext.Log.Println("fenestra received chat message")
			}
		}
	}
}

func init() {
	if plugincoreopts.BuildOptions.IsPluginHardwired() {
		return
	}
	peerLib, err := os.Open("plugins/fenestra.so")
	if err != nil {
		fmt.Fprintln(os.Stderr, "Fenestra unable to sha256 plugin")
		return
	}

	defer peerLib.Close()

	h := sha256.New()
	if _, err := io.Copy(h, peerLib); err != nil {
		fmt.Fprintf(os.Stderr, "Unable to copy file for sha256 of plugin: %s\n", err)
		return
	}
	sha := hex.EncodeToString(h.Sum(nil))

	fmt.Fprintf(os.Stderr, "Fenestra Version: %s\n", sha)
}

func send_dfstat() {
	if configContext == nil || configContext.DfsChan == nil || dfstat == nil {
		fmt.Fprintln(os.Stderr, "Dataflow Statistic channel not initialized properly for fenestra.")
		return
	}
	dfsctx, _, err := dfstat.GetDeliverStatCtx()
	if err != nil {
		configContext.Log.Println("Failed to get dataflow statistic context: ", err)
		send_err(err)
		return
	}
	tccore.SendDfStat(configContext, dfsctx, dfstat)
}

func send_err(err error) {
	if configContext == nil || configContext.ErrorChan == nil || err == nil {
		fmt.Fprintln(os.Stderr, "Failure to send error message, error channel not initialized properly for fenestra.")
		return
	}
	if dfstat != nil {
		dfsctx, _, err := dfstat.GetDeliverStatCtx()
		if err != nil {
			configContext.Log.Println("Failed to get dataflow statistic context: ", err)
			return
		}
		dfstat.UpdateDataFlowStatistic(dfsctx.FlowGroup,
			dfsctx.FlowName,
			dfsctx.StateName,
			dfsctx.StateCode,
			2,
			func(msg string, err error) {
				configContext.Log.Println(msg, err)
			})
		tccore.SendDfStat(configContext, dfsctx, dfstat)
	}
	*configContext.ErrorChan <- err
}

func start(pluginName string) {
	if configContext == nil {
		fmt.Fprintln(os.Stderr, "no config context initialized for fenestra")
		return
	}
	// The GUI is opened only by tf; plugin startup must not block on a window.
	DetailedElements = data.Environments()
	go func(cmd_send_chan *chan tccore.KernelCmd) {
		if cmd_send_chan != nil && *cmd_send_chan != nil {
			*cmd_send_chan <- tccore.KernelCmd{PluginName: pluginName, Command: tccore.PLUGIN_EVENT_START}
		}
	}(configContext.CmdSenderChan)
	dfstat = tccore.InitDataFlow(nil, configContext.ArgosId, false)
	dfstat.UpdateDataFlowStatistic("System", pluginName, "Start up", "1", 1, func(msg string, err error) {
		configContext.Log.Println(msg, err)
	})
	send_dfstat()
}

func stop() {
	viewMu.Lock()
	if viewCmd != nil {
		viewCmd.Process.Kill()
	}
	viewMu.Unlock()
	if configContext != nil {
		configContext.Log.Println("Fenestra received shutdown message from kernel.")
		configContext.Log.Println("Stopping server")
	}
	if configContext != nil && dfstat != nil {
		configContext.Log.Println("Stopped server")
		configContext.Log.Println("Stopped server for fenestra.")
		dfstat.UpdateDataFlowStatistic("System",
			pluginNameVar,
			"Shutdown",
			"0",
			1, func(msg string, err error) {
				if err != nil {
					configContext.Log.Println(tccore.SanitizeForLogging(err.Error()))
				} else {
					configContext.Log.Println(tccore.SanitizeForLogging(msg))
				}
			})
		send_dfstat()
		if configContext.CmdSenderChan != nil && *configContext.CmdSenderChan != nil {
			*configContext.CmdSenderChan <- tccore.KernelCmd{PluginName: pluginNameVar, Command: tccore.PLUGIN_EVENT_STOP}
		}
	}
	dfstat = nil
}

func SetConfigContext(cc *tccore.ConfigContext) {
	configContext = cc
	DetailedElements = data.Environments()
}

func GetConfigContext(pluginName string) *tccore.ConfigContext {
	return configContext
}

func GetConfigPaths(pluginName string) []string {
	return []string{
		COMMON_PATH,
		HELLO_CERT,
		HELLO_KEY,
	}
}

func PostInit(ctx *tccore.ConfigContext) {
	configContext = ctx
	configContext.Start = start
	sender = *configContext.ErrorChan
	go receiverFenestra(*configContext.CmdReceiverChan)
}

func Init(pluginName string, properties *map[string]any) {
	var err error
	pluginNameVar = pluginName
	configContext, err = tccore.Init(
		properties,
		tccore.TRCSHHIVEK_CERT,
		tccore.TRCSHHIVEK_KEY,
		COMMON_PATH,
		"hiveplugin",
		start,
		receiverFenestra,
		chatReceiver,
	)
	if err != nil {
		if properties != nil && (*properties)["log"] != nil {
			(*properties)["log"].(*log.Logger).Printf("Initialization error: %v", err)
		}
		return
	}
	if configContext.ErrorChan != nil {
		sender = *configContext.ErrorChan
	}
	var certbytes []byte
	var keybytes []byte
	if cert, ok := (*properties)[HELLO_CERT].([]byte); ok && len(cert) > 0 {
		certbytes = cert
		(*configContext.ConfigCerts)[HELLO_CERT] = certbytes
	}
	if key, ok := (*properties)[HELLO_KEY].([]byte); ok && len(key) > 0 {
		keybytes = key
		(*configContext.ConfigCerts)[HELLO_KEY] = keybytes
	}
	if _, ok := (*properties)[COMMON_PATH]; !ok {
		fmt.Fprintln(os.Stderr, "Missing common config components")
		return
	}
}

func GetPluginMessages(pluginName string) []string {
	return []string{}
}
