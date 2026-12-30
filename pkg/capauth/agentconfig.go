package capauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/kernelopts"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
	prod "github.com/trimble-oss/tierceron-core/v2/prod"
	"github.com/trimble-oss/tierceron-hat/cap"
	"github.com/trimble-oss/tierceron-hat/cap/tap"
	captiplib "github.com/trimble-oss/tierceron-hat/captip/captiplib"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
	"github.com/trimble-oss/tierceron/buildopts/saltyopts"
	certutil "github.com/trimble-oss/tierceron/pkg/core/util/cert"
	"github.com/trimble-oss/tierceron/pkg/tls"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	helperkv "github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

type AgentConfigs struct {
	*cap.FeatherContext
	AgentToken      *string
	FeatherHostPort *string
	DeployRoleID    *string
	Deployments     *string
	Env             *string
	Drone           *bool
	cachedCreds     credentials.TransportCredentials
	cachedCredsErr  error
	credsOnce       sync.Once
}

type TrcshDriverConfig struct {
	DriverConfig *config.DriverConfig
	PluginName   string
	FeatherCtx   *cap.FeatherContext
	FeatherCtlCb func(*cap.FeatherContext, string) error
}

var letterRunes = []rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")

var gTrcHatSecretsPort string = ""

const (
	featherRootCertTemplatePath     = "Common/serviceclientcert.pem.mf.tmpl"
	featherListenerCertTemplatePath = "Common/servicecert.crt.mf.tmpl"
	featherListenerKeyTemplatePath  = "Common/servicekey.key.mf.tmpl"
)

func LoadFeatherTLSConfig(driverConfig *config.DriverConfig, mod *helperkv.Modifier, serverName string, logger *log.Logger) (*cap.FeatherTLSConfig, error) {
	if mod == nil {
		return nil, errors.New("missing vault modifier for feather TLS")
	}
	rootCertPath := featherRootCertTemplatePath
	if prod.IsProd() {
		rootCertPath = "Common/serviceclientcert.pem.mf.tmpl"
	}
	mod.Reset()

	rootCertBytes, err := certutil.AddToCache(rootCertPath, driverConfig, mod)
	if err != nil {
		return nil, err
	}

	tlsConfig := cap.NewFeatherPEMTLSConfig(nil, nil, rootCertBytes)
	if tlsConfig != nil && len(serverName) > 0 {
		tlsConfig.ServerName = &serverName
	}
	return tlsConfig, nil
}

func LoadFeatherServerTLSMaterial(driverConfig *config.DriverConfig, mod *helperkv.Modifier, serverName string, logger *log.Logger) (*cap.FeatherTLSConfig, credentials.TransportCredentials, *config.DriverConfig, error) {
	if mod == nil {
		return nil, nil, nil, errors.New("missing vault modifier for feather TLS")
	}
	listenerCertPath := featherListenerCertTemplatePath
	listenerKeyPath := featherListenerKeyTemplatePath
	rootCertPath := featherRootCertTemplatePath
	if prod.IsProd() {
		listenerCertPath = "Common/servicecert.crt.mf.tmpl"
		listenerKeyPath = "Common/servicekey.key.mf.tmpl"
		rootCertPath = "Common/serviceclientcert.pem.mf.tmpl"
	}
	mod.Reset()
	listenerCertBytes, err := certutil.AddToCache(listenerCertPath, driverConfig, mod)
	if err != nil || listenerCertBytes == nil || len(*listenerCertBytes) == 0 {
		if err == nil {
			err = errors.New("missing listener cert bytes for feather TLS")
		}
		return nil, nil, nil, err
	}
	listenerKeyBytes, err := certutil.AddToCache(listenerKeyPath, driverConfig, mod)
	if err != nil || listenerKeyBytes == nil || len(*listenerKeyBytes) == 0 {
		if err == nil {
			err = errors.New("missing listener key bytes for feather TLS")
		}
		return nil, nil, nil, err
	}
	rootCertBytes, err := certutil.AddToCache(rootCertPath, driverConfig, mod)
	if err != nil || rootCertBytes == nil || len(*rootCertBytes) == 0 {
		if err == nil {
			err = errors.New("missing root cert bytes for feather TLS")
		}
		return nil, nil, nil, err
	}

	featherTLSConfig := cap.NewFeatherPEMTLSConfig(listenerCertBytes, listenerKeyBytes, rootCertBytes)
	if featherTLSConfig != nil && len(serverName) > 0 {
		featherTLSConfig.ServerName = &serverName
	}
	tapCredentials, err := tls.GetServerCredentialsFromPEM(*listenerCertBytes, *listenerKeyBytes, false)
	if err != nil {
		return nil, nil, nil, err
	}
	return featherTLSConfig, tapCredentials, driverConfig, nil
}

func getTransportCredentialsFromTLSConfig(featherTLSConfig *cap.FeatherTLSConfig, insecureSkipVerify bool) (credentials.TransportCredentials, error) {
	if featherTLSConfig == nil || featherTLSConfig.RootCertPEM == nil || len(*featherTLSConfig.RootCertPEM) == 0 {
		return nil, errors.New("missing feather TLS root certificate")
	}
	serverName := ""
	if featherTLSConfig.ServerName != nil {
		serverName = *featherTLSConfig.ServerName
	}
	return tls.GetTransportCredentialsFromCertBytes(*featherTLSConfig.RootCertPEM, insecureSkipVerify, serverName)
}

func randomString(n int) string {
	b := make([]rune, n)
	for i := range b {
		b[i] = letterRunes[rand.Intn(len(letterRunes))]
	}
	return string(b)
}

func ValidateVhost(host string, protocol string, skipPort bool, logger ...*log.Logger) error {
	return ValidateVhostInverse(host, protocol, false, skipPort, logger...)
}

func ValidateVhostDomain(host string) error {
	for _, domain := range coreopts.BuildOptions.GetSupportedDomains(prod.IsProd()) {
		if strings.HasSuffix(host, domain) {
			return nil
		}
	}
	return errors.New("Bad host: " + host)
}

func ValidateVhostInverse(host string, protocol string, inverse bool, skipPort bool, logger ...*log.Logger) error {
	if !strings.HasPrefix(host, protocol) || (len(protocol) > 0 && !strings.HasPrefix(protocol, "https")) {
		if len(logger) > 0 {
			logger[0].Printf("missing required protocol: %s", protocol)
		}
		return fmt.Errorf("missing required protocol: %s", protocol)
	}
	var ip string
	hostname := host
	hostname = host[len(protocol):]
	// Remove remaining invalid characters from host
	for {
		if strings.HasPrefix(hostname, ":") {
			hostname = hostname[strings.Index(hostname, ":")+1:]
		} else if strings.HasPrefix(hostname, "/") {
			hostname = hostname[strings.Index(hostname, "/")+1:]
		} else {
			break
		}
	}
	if strings.Contains(hostname, ":") {
		hostname = hostname[:strings.Index(hostname, ":")]
	}
	if strings.Contains(hostname, "/") {
		hostname = hostname[:strings.Index(hostname, "/")]
	}
	ips, err := net.LookupIP(hostname)
	if err != nil {
		if len(ips) == 0 && strings.Contains(hostname, ".test") {
			ip = "127.0.0.1"
		} else {
			fmt.Fprintln(os.Stderr, "Error looking up host ip address, please confirm current tierceron vault host name and ip.")
			fmt.Fprintln(os.Stderr, err)
			if len(logger) > 0 {
				logger[0].Println("Error looking up host ip address, please confirm current tierceron vault host name and ip.")
				logger[0].Println(err)
			}
			return errors.New("Bad host: " + host)
		}
	}
	if len(ips) > 0 {
		ip = ips[0].String()
	}

	for _, endpoint := range coreopts.BuildOptions.GetSupportedEndpoints(prod.IsProd()) {
		if inverse {
			if endpoint[1] == "n/a" || endpoint[1] == ip {
				// format protocol if non-empty
				if len(protocol) > 0 && !strings.HasSuffix(protocol, "://") {
					if strings.Contains(protocol, ":") {
						protocol = protocol[:strings.Index(protocol, ":")]
					}
					protocol = protocol + "://"
				}
				if strings.Contains(fmt.Sprintf("%s%s", protocol, endpoint[0]), host) || (skipPort && strings.Contains(endpoint[0], hostname)) {
					return nil
				}
			} else {
				fmt.Fprintf(os.Stderr, "Invalid IP address of supported domain: %s \n", ip)
				fmt.Fprintln(os.Stderr, "Please confirm current tierceron vault host name and ip.")
				if len(logger) > 0 {
					logger[0].Printf("Invalid IP address of supported domain: %s Please confirm current tierceron vault host name and ip.\n", ip)
				}
				return errors.New("Bad host: " + host)
			}
		} else {
			protocolHost := host
			if !strings.HasPrefix(host, "https://") {
				protocolHost = fmt.Sprintf("https://%s", host)
			}
			protocolEndpoint := endpoint[0]
			if !strings.HasPrefix(endpoint[0], "https://") {
				protocolEndpoint = fmt.Sprintf("https://%s", endpoint[0])
			}
			if strings.HasPrefix(protocolEndpoint, protocolHost) || (skipPort && strings.Contains(protocolEndpoint, hostname)) {
				if endpoint[1] == "n/a" || endpoint[1] == ip {
					return nil
				} else {
					fmt.Fprintf(os.Stderr, "Invalid IP address of supported domain: %s \n", ip)
					fmt.Fprintln(os.Stderr, "Please confirm current tierceron vault host name and ip.")
					if len(logger) > 0 {
						logger[0].Printf("Invalid IP address of supported domain: %s \n", ip)
						logger[0].Println("Please confirm current tierceron vault host name and ip.")
					}
					return errors.New("Bad host: " + host)
				}
			}
		}
	}
	return errors.New("Bad host: " + host)
}

func (agentconfig *AgentConfigs) getTransportCreds() (credentials.TransportCredentials, error) {
	agentconfig.credsOnce.Do(func() {
		agentconfig.cachedCreds, agentconfig.cachedCredsErr = getTransportCredentialsFromTLSConfig(agentconfig.TLSConfig, false)
	})
	if agentconfig.cachedCredsErr != nil {
		return nil, agentconfig.cachedCredsErr
	}
	if agentconfig.cachedCreds == nil {
		return nil, errors.New("missing cap transport credentials")
	}
	return agentconfig.cachedCreds, nil
}

func (agentconfig *AgentConfigs) RetryingPenseFeatherQuery(pense string) (*string, error) {
	return agentconfig.RetryingPenseFeatherQueryWithContext(agentconfig.FeatherContext, pense)
}

func (agentconfig *AgentConfigs) RetryingPenseFeatherQueryWithContext(featherCtx *cap.FeatherContext, pense string) (*string, error) {
	const (
		maxRetries = 17
		retrySleep = 300 * time.Millisecond
	)
	creds, credErr := agentconfig.getTransportCreds()
	if credErr != nil {
		return nil, credErr
	}

	err := ValidateVhost(*agentconfig.FeatherHostPort, "", true)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.Dial(*agentconfig.FeatherHostPort, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	c := cap.NewCapClient(conn)

	var featherErr error
	retry := 0
	for retry < maxRetries {
		result, err := agentconfig.penseFeatherQueryWithClient(featherCtx, pense, c)

		if err != nil || result == nil || *result == "...." {
			featherErr = err
			time.Sleep(retrySleep)
			retry = retry + 1
		} else {
			return result, err
		}
	}
	if featherErr != nil && featherCtx.Log != nil {
		featherCtx.Log.Println("RetryingPenseFeatherQueryWithContext: " + featherErr.Error())
	}
	return nil, errors.New("unavailable secrets")
}

func (agentconfig *AgentConfigs) penseFeatherQueryWithClient(featherCtx *cap.FeatherContext, pense string, c cap.CapClient) (*string, error) {
	penseCode := randomString(12 + rand.Intn(7))
	penseArray := sha256.Sum256([]byte(penseCode))
	penseSum := hex.EncodeToString(penseArray[:])
	penseSum = penseSum + saltyopts.BuildOptions.GetSaltyGuardian()

	var r *cap.PenseReply
	var err error
	retry := 0

	for {
		// Contact the server and print out its response.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
		_, err := c.Pense(ctx, &cap.PenseRequest{Pense: "", PenseIndex: ""})
		cancel()
		if err != nil {
			st, ok := status.FromError(err)

			if ok && (retry < 5) && st.Code() == codes.Unavailable {
				retry = retry + 1
				continue
			} else {
				return nil, err
			}
		} else {
			break
		}
	}

	_, featherErr := cap.FeatherWriter(featherCtx, penseSum)
	if featherErr != nil {
		return nil, featherErr
	}

	for {
		penseCtx, penseCancel := context.WithTimeout(context.Background(), time.Second*5)
		r, err = c.Pense(penseCtx, &cap.PenseRequest{Pense: penseCode, PenseIndex: pense})
		penseCancel()
		if err != nil {
			st, ok := status.FromError(err)

			if ok && (retry < 5) && st.Code() == codes.Unavailable {
				retry = retry + 1
				continue
			} else {
				return nil, err
			}
		} else {
			break
		}
	}

	var penseProtect *string
	rPense := r.GetPense()
	penseProtect = &rPense
	if err := memprotectopts.MemProtect(nil, penseProtect); err != nil {
		return nil, err
	}

	return penseProtect, nil
}

func (agentconfig *AgentConfigs) PenseFeatherQuery(featherCtx *cap.FeatherContext, pense string) (*string, error) {
	creds, credErr := agentconfig.getTransportCreds()
	if credErr != nil {
		return nil, credErr
	}

	err := ValidateVhost(*agentconfig.FeatherHostPort, "", true)
	if err != nil {
		return nil, err
	}

	conn, err := grpc.Dial(*agentconfig.FeatherHostPort, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	return agentconfig.penseFeatherQueryWithClient(featherCtx, pense, cap.NewCapClient(conn))
}

func NewAgentConfig(driverConfig *config.DriverConfig,
	agentTokenName string,
	env string,
	acceptRemoteFunc func(*cap.FeatherContext, int, string) (bool, error),
	interruptedFunc func(*cap.FeatherContext) error,
	initNewTrcsh bool,
	isShellRunner bool,
	logger *log.Logger,
	drone ...*bool,
) (*AgentConfigs, *TrcShConfig, error) {
	if isShellRunner {
		if eUtils.RefLength(driverConfig.CoreConfig.TokenCache.VaultAddressPtr) > 0 {
			if err := driverConfig.CoreConfig.TokenCache.SetVaultAddress(driverConfig.CoreConfig.TokenCache.VaultAddressPtr); err != nil {
				return nil, nil, err
			}
		}
		return &AgentConfigs{Env: &env}, &TrcShConfig{
			IsShellRunner: isShellRunner,
			Env:           env,
			EnvContext:    env,
			TokenCache:    driverConfig.CoreConfig.TokenCache,
		}, nil
	}
	agentTokenPtr := driverConfig.CoreConfig.TokenCache.GetToken(agentTokenName)
	if agentTokenPtr == nil {
		logger.Println("trcsh Failed to bootstrap")
		return nil, nil, errors.New("missing required agent auth")
	}
	if logger != nil {
		logger.Printf(".")
	} else {
		fmt.Fprintf(os.Stderr, ".")
	}

	mod, modErr := helperkv.NewModifier(false, agentTokenPtr, driverConfig.CoreConfig.TokenCache.VaultAddressPtr, env, nil, true, nil)
	if modErr != nil {
		logger.Println("trcsh Failed to bootstrap")
		os.Exit(-1)
	}
	mod.Direct = true
	envParts := strings.Split(env, "-")
	mod.Env = envParts[0]

	if logger != nil {
		logger.Printf(".")
	} else {
		fmt.Fprintf(os.Stderr, ".")
	}

	data, readErr := mod.ReadData(agentCursorConfigPath())
	defer func(m *helperkv.Modifier, e string) {
		m.Env = e
	}(mod, env)

	if logger != nil {
		logger.Printf(".")
	} else {
		fmt.Fprintf(os.Stderr, ".")
	}

	if readErr != nil {
		return nil, nil, readErr
	} else {
		if logger != nil {
			logger.Printf(".")
		} else {
			fmt.Fprintf(os.Stderr, ".")
		}
		if data["trcHatEncryptPass"] == nil ||
			data["trcHatEncryptSalt"] == nil ||
			data["trcHatHandshakeCode"] == nil ||
			data["trcHatEnv"] == nil ||
			data["trcHatHost"] == nil {
			return nil, nil, errors.New("missing required secrets: possible missing secrets or lack of permissions for provided token")
		}
		trcHatHostLocal := new(string)
		trcHatEncryptPass := data["trcHatEncryptPass"].(string)
		if err := memprotectopts.MemProtect(nil, &trcHatEncryptPass); err != nil {
			return nil, nil, err
		}
		trcHatEncryptSalt := data["trcHatEncryptSalt"].(string)
		if err := memprotectopts.MemProtect(nil, &trcHatEncryptSalt); err != nil {
			return nil, nil, err
		}
		hatHandshakeHostAddr := fmt.Sprintf("%s:%s", data["trcHatHost"].(string), data["trcHatHandshakePort"].(string))
		if err := memprotectopts.MemProtect(nil, &hatHandshakeHostAddr); err != nil {
			return nil, nil, err
		}
		trcHatHandshakeCode := data["trcHatHandshakeCode"].(string)
		if err := memprotectopts.MemProtect(nil, &trcHatHandshakeCode); err != nil {
			return nil, nil, err
		}
		sessionIdentifier := "sessionIdDynamicFill"

		hatFeatherHostAddr := fmt.Sprintf("%s:%s", data["trcHatHost"].(string), data["trcHatSecretsPort"].(string))
		if err := memprotectopts.MemProtect(nil, &hatFeatherHostAddr); err != nil {
			return nil, nil, err
		}
		var trcHatEnv string
		if strings.HasPrefix(env, data["trcHatEnv"].(string)) {
			trcHatEnv = env
		} else {
			trcHatEnv = data["trcHatEnv"].(string)
		}
		if logger != nil {
			logger.Printf(".")
		} else {
			fmt.Fprintf(os.Stderr, ".")
		}

		deployments := "bootstrap"
		isDrone := false
		if len(drone) > 0 {
			isDrone = *drone[0]
		}
		featherTLSConfig, tlsErr := LoadFeatherTLSConfig(driverConfig, mod, data["trcHatHost"].(string), logger)
		if tlsErr != nil {
			return nil, nil, tlsErr
		}
		agentconfig := &AgentConfigs{
			FeatherContext: captiplib.FeatherCtlInit(nil,
				trcHatHostLocal,
				&trcHatEncryptPass,
				&trcHatEncryptSalt,
				&hatHandshakeHostAddr,
				&trcHatHandshakeCode,
				&sessionIdentifier,
				&env,
				featherTLSConfig,
				acceptRemoteFunc, interruptedFunc),
			AgentToken:      agentTokenPtr,
			FeatherHostPort: &hatFeatherHostAddr,
			DeployRoleID:    new(string),
			Deployments:     &deployments,
			Env:             &trcHatEnv,
			Drone:           &isDrone,
		}
		agentconfig.FeatherContext.Log = driverConfig.CoreConfig.Log

		if !initNewTrcsh {
			return agentconfig, nil, nil
		}

		trcshConfig := &TrcShConfig{
			Env:           trcHatEnv,
			IsShellRunner: isShellRunner,
			EnvContext:    trcHatEnv,
			TokenCache:    driverConfig.CoreConfig.TokenCache,
		}

		var bambooRolePtr *string
		var wickerRole string
		var pluginAnyPtr *string
		var vaultAddressPtr *string
		var penseError error
		// Chewbacca -- Local debug
		// if true {
		// 	configRole := os.Getenv("CONFIG_ROLE")
		// 	bambooRolePtr = &configRole
		// 	wickerRole = os.Getenv("WICKER_ROLE")
		// 	vaddress := os.Getenv("VAULT_ADDR")
		// 	vaultAddressPtr = &vaddress
		// 	sasaRole := os.Getenv("SASA_ROLE")
		// 	roleID, secretID, ok := strings.Cut(sasaRole, ":")
		// 	if !ok || roleID == "" || secretID == "" || strings.Contains(secretID, ":") {
		// 		return nil, nil, errors.New("invalid SASA_ROLE: expected role-id:secret-id")
		// 	}
		// 	if err := trcshConfig.TokenCache.SetVaultAddress(vaultAddressPtr); err != nil {
		// 		return nil, nil, err
		// 	}
		// 	roleName, tokenName := "sasa", "config_token_pluginany"
		// 	if err := trcshConfig.TokenCache.AddRoleStr(roleName, &sasaRole); err != nil {
		// 		return nil, nil, err
		// 	}
		// 	// AutoAuth caches the plugin token and expiration; don't re-add it via pluginAnyPtr.
		// 	current := driverConfig.CoreConfig.CurrentTokenNamePtr
		// 	debugDriver := &config.DriverConfig{CoreConfig: driverConfig.CoreConfig, IsShellCommand: true}
		// 	err := eUtils.AutoAuth(debugDriver, &tokenName, nil, &trcHatEnv, nil, &roleName, false)
		// 	driverConfig.CoreConfig.CurrentTokenNamePtr = current
		// 	if err != nil {
		// 		return nil, nil, fmt.Errorf("authenticate sasa: %w", err)
		// 	}
		// 	if eUtils.RefLength(trcshConfig.TokenCache.GetToken(tokenName)) == 0 {
		// 		return nil, nil, errors.New("sasa returned an empty plugin token")
		// 	}
		// }
		// End Chewbacca
		if eUtils.RefLength(bambooRolePtr) == 0 {
			bambooRolePtr, penseError = agentconfig.RetryingPenseFeatherQuery("configrole")
			if penseError != nil {
				return nil, nil, penseError
			}
			if logger != nil {
				logger.Printf(".")
			} else {
				fmt.Fprintf(os.Stderr, ".")
			}
		}
		if err := driverConfig.CoreConfig.TokenCache.AddRoleStr("bamboo", bambooRolePtr); err != nil {
			return nil, nil, err
		}

		if err := loadKernelWickerRole(agentconfig, driverConfig.CoreConfig.TokenCache, wickerRole); err != nil {
			return nil, nil, err
		}

		if eUtils.RefLength(vaultAddressPtr) == 0 {
			vaultAddressPtr, penseError = agentconfig.RetryingPenseFeatherQuery("caddress")
			if penseError != nil {
				return nil, nil, penseError
			}
			if logger != nil {
				logger.Printf(".")
			} else {
				fmt.Fprintf(os.Stderr, ".")
			}
		}
		if err := driverConfig.CoreConfig.TokenCache.SetVaultAddress(vaultAddressPtr); err != nil {
			return nil, nil, err
		}

		if eUtils.RefLength(pluginAnyPtr) == 0 {
			if kernelopts.BuildOptions.IsKernel() && driverConfig.CoreConfig.TokenCache.GetToken("config_token_pluginany") == nil {
				pluginAnyPtr, penseError = agentconfig.RetryingPenseFeatherQuery("token")
				if penseError != nil {
					return nil, nil, penseError
				}

				if logger != nil {
					logger.Printf(".")
				} else {
					fmt.Fprintf(os.Stderr, ".")
				}
			}
		}
		if eUtils.RefLength(pluginAnyPtr) > 0 {
			if err := driverConfig.CoreConfig.TokenCache.AddToken("config_token_pluginany", pluginAnyPtr); err != nil {
				return nil, nil, err
			}
		}
		return agentconfig, trcshConfig, nil
	}
}

func NewTlsFeatherConfig(agentconfig *AgentConfigs, driverConfig *config.DriverConfig, serverName string, logger *log.Logger) error {
	if agentconfig == nil || agentconfig.FeatherContext == nil {
		return errors.New("missing agent config for TLS setup")
	}
	if driverConfig == nil || driverConfig.CoreConfig == nil || driverConfig.CoreConfig.TokenCache == nil {
		return errors.New("missing driver config for TLS setup")
	}

	wantedTokenName := fmt.Sprintf("config_token_%s", eUtils.GetEnvBasis(driverConfig.CoreConfig.Env))
	configToken := driverConfig.CoreConfig.TokenCache.GetToken(wantedTokenName)

	// If token not in cache, fetch it using AutoAuth
	if configToken == nil {
		var tokenPtr *string
		roleEntity := "bamboo"
		autoAuthErr := eUtils.AutoAuth(driverConfig, &wantedTokenName, &tokenPtr, &driverConfig.CoreConfig.Env, &driverConfig.CoreConfig.EnvBasis, &roleEntity, false)
		if autoAuthErr != nil {
			return errors.New("failed to fetch config token via AutoAuth: " + autoAuthErr.Error())
		}

		if tokenPtr == nil {
			return errors.New("failed to fetch config token via AutoAuth.")
		}

		configToken = tokenPtr

		// Cache the token for future use
		if err := driverConfig.CoreConfig.TokenCache.AddToken(wantedTokenName, configToken); err != nil {
			return err
		}
	}

	mod, modErr := helperkv.NewModifier(false, configToken, driverConfig.CoreConfig.TokenCache.VaultAddressPtr, driverConfig.CoreConfig.Env, nil, true, nil)
	if modErr != nil {
		return modErr
	}

	featherTLSConfig, tlsErr := LoadFeatherTLSConfig(driverConfig, mod, serverName, logger)
	if tlsErr != nil {
		return tlsErr
	}

	agentconfig.FeatherContext.TLSConfig = featherTLSConfig
	return nil
}

func PenseQuery(trcshDriverConfig *TrcshDriverConfig, capPath string, pense string) (*string, error) {
	penseCode := randomString(12 + rand.Intn(7))
	penseArray := sha256.Sum256([]byte(penseCode))
	penseSum := hex.EncodeToString(penseArray[:])

	penseEye, capWriteErr := tap.TapWriter(capPath, penseSum)

	if trcHtSp, trcHSPOk := penseEye["trcHatSecretsPort"]; trcHSPOk {
		if gTrcHatSecretsPort != trcHtSp {
			gTrcHatSecretsPort = trcHtSp
		}
	}

	wantsFeathering := false
	if trcHtWf, trcHWFOk := penseEye["trcHatWantsFeathering"]; trcHWFOk {
		if trcHtWf == "true" {
			wantsFeathering = true
		}
	}

	if capWriteErr != nil || gTrcHatSecretsPort == "" {
		fmt.Fprintln(os.Stderr, "Code 54 failure...  Possible deploy components mismatch..")
		return new(string), errors.New("tap writer error")
	}

	creds, err := tls.GetLoopBackTransportCredentials()
	if err != nil {
		return nil, err
	}
	dialOptions := grpc.WithTransportCredentials(creds)

	capHatIpAddr := LoopBackAddr()
	if wantsFeathering {
		capHatIpAddr, err = TrcNetAddr()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Code 55 failure...  Possible deploy components mismatch..")
			return new(string), errors.New("tap writer error")
		}
	}

	conn, err := grpc.Dial(fmt.Sprintf("%s:%s", capHatIpAddr, gTrcHatSecretsPort), dialOptions)
	if err != nil {
		return new(string), err
	}
	defer conn.Close()
	c := cap.NewCapClient(conn)

	// Contact the server and print out its response.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)

	r, penseErr := c.Pense(ctx, &cap.PenseRequest{Pense: penseCode, PenseIndex: pense})
	defer cancel()
	if penseErr != nil {
		return new(string), errors.Join(errors.New("pense error"), penseErr)
	}
	var penseProtect *string
	rPense := r.GetPense()
	penseProtect = &rPense
	if err := memprotectopts.MemProtect(nil, penseProtect); err != nil {
		return nil, err
	}

	return penseProtect, nil
}
