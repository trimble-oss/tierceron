package servercapauth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron-hat/cap"
	"github.com/trimble-oss/tierceron-hat/cap/tap"
	"github.com/trimble-oss/tierceron/buildopts/cursoropts"
	"github.com/trimble-oss/tierceron/buildopts/saltyopts"
	"github.com/trimble-oss/tierceron/pkg/capauth"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	"github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

var onceMemo sync.Once

type FeatherAuth struct {
	EncryptPass   string
	EncryptSalt   string
	HandshakePort string
	SecretsPort   string
	HandshakeCode string
	TLSConfig     *cap.FeatherTLSConfig
	TapCreds      credentials.TransportCredentials
	RoleTokens    *cache.TokenCache
	TokenReloader *cache.TokenReloader
}

// ValidateTrcshPathSha - if at least one plugin is properly certified, return true.
func ValidateTrcshPathSha(driverConfig *config.DriverConfig, mod *kv.Modifier, pluginConfig map[string]any, logger *log.Logger) (bool, error) {
	logger.Printf("ValidateTrcshPathSha start\n")

	trustsMap := cursoropts.BuildOptions.GetTrusts()
	logger.Printf("Validating %d trusts\n", len(trustsMap))

	// If no trusts configured, skip validation
	if len(trustsMap) == 0 {
		logger.Printf("ValidateTrcshPathSha completing with no trusts to validate\n")
		return true, nil
	}

	for _, trustData := range trustsMap {
		logger.Printf("Validating %s\n", trustData[0])

		certifyMap, err := mod.ReadData(fmt.Sprintf("super-secrets/Index/TrcVault/trcplugin/%s/Certify", trustData[0]))
		if err != nil {
			logger.Printf("Validating Certification failure for %s %s\n", trustData[0], err)
			continue
		}

		if _, ok := certifyMap["trcsha256"]; ok {
			peerExe, err := os.Open(trustData[1])
			if err != nil {
				logger.Printf("ValidateTrcshPathSha failed to open %s: %s\n", trustData[1], err.Error())
				continue
			}
			defer peerExe.Close()

			return true, nil
			// TODO: Check previous 10 versions?  If any match, then
			// return ok....

			// if _, err := io.Copy(h, peerExe); err != nil {
			// 	continue
			// }
			// if certifyMap["trcsha256"].(string) == hex.EncodeToString(h.Sum(nil)) {
			// 	return true, nil
			// }
		} else {
			logger.Printf("Missing certification trcsha256 for %s\n", trustData[0])
			continue
		}
	}

	logger.Printf("ValidateTrcshPathSha completing with failure - no valid trusts found\n")
	return false, errors.New("no valid certification found in any trust")
}

func Init(driverConfig *config.DriverConfig, mod *kv.Modifier, pluginConfig map[string]any, wantsFeathering bool, logger *log.Logger) (*FeatherAuth, error) {
	trustsMap := cursoropts.BuildOptions.GetTrusts()
	tapMap := map[string]string{}
	tapGroup := "azuredeploy"
	for _, trustData := range trustsMap {
		certifyMap, err := mod.ReadData(fmt.Sprintf("super-secrets/Index/TrcVault/trcplugin/%s/Certify", trustData[0]))
		if err != nil {
			logger.Printf("Certification failure on expected plugin: %s\n", trustData[0])
			continue
		}
		if _, ok := certifyMap["trcsha256"].(string); ok {
			logger.Println("Registering cap auth.")
			tapGroup = trustData[2]
			tapMap[trustData[1]] = certifyMap["trcsha256"].(string)
		}
	}

	if len(cursoropts.BuildOptions.GetCapPath()) > 0 {
		go func() {
			retryCap := 0
			for retryCap < 5 {
				// err := cap.Tap("/home/jrieke/workspace/Github/tierceron/plugins/deploy/target/trcsh", certifyMap["trcsha256"].(string), "azuredeploy", true)
				// err := tap.Tap("/home/jrieke/workspace/Github/tierceron/trcsh/__debug_bin", certifyMap["trcsha256"].(string), "azuredeploy", true)

				err := tap.Tap(cursoropts.BuildOptions.GetCapPath(), tapMap, tapGroup, false)
				if err != nil {
					logger.Println("Cap failure with error: " + err.Error())
					retryCap++
				} else {
					retryCap = 0
				}
			}
			logger.Println("Mad hat cap failure.")
		}()
	} else {
		logger.Println("Skipping cap init.  No cap path provided.")
	}

	if !wantsFeathering {
		// Feathering not supported in staging/prod non messenger at this time.
		featherMap, _ := mod.ReadData(cursoropts.BuildOptions.GetCursorConfigPath())
		if _, ok := featherMap["trcHatSecretsPort"].(string); ok {
			featherTLSConfig, tapCreds, _, tlsErr := capauth.LoadFeatherServerTLSMaterial(driverConfig, mod, "", logger)
			if tlsErr != nil {
				return nil, tlsErr
			}
			featherAuth := &FeatherAuth{EncryptPass: "", EncryptSalt: "", HandshakePort: "", SecretsPort: featherMap["trcHatSecretsPort"].(string), HandshakeCode: "", TLSConfig: featherTLSConfig, TapCreds: tapCreds}
			return featherAuth, nil
		} else {
			logger.Println("Invalid format non string trcHatSecretsPort")
		}

		logger.Println("Mad hat cap failure port init.")
		return nil, nil
	}

	logger.Println("Feathering check.")
	featherMap, _ := mod.ReadData(cursoropts.BuildOptions.GetCursorConfigPath())
	// TODO: enable error validation when secrets are stored...
	// if err != nil {
	// 	return nil, err
	// }
	if featherMap != nil {
		featherTLSConfig, tapCreds, _, tlsErr := capauth.LoadFeatherServerTLSMaterial(driverConfig, mod, "", logger)
		if tlsErr != nil {
			return nil, tlsErr
		}
		okMap := true
		for _, key := range []string{
			"trcHatEncryptPass",
			"trcHatEncryptSalt",
			"trcHatHandshakePort",
			"trcHatHandshakeCode",
			"trcHatSecretsPort",
		} {
			if keyI, ok := featherMap[key]; ok {
				if _, ok := keyI.(string); !ok {
					logger.Printf("Bad %s\n", key)
					okMap = false
					break
				}
			} else {
				logger.Printf("Bad %s\n", key)
				okMap = false
				break
			}
		}

		if okMap {
			logger.Println("Feathering provided.")
			featherAuth := &FeatherAuth{EncryptPass: featherMap["trcHatEncryptPass"].(string), EncryptSalt: featherMap["trcHatEncryptSalt"].(string), HandshakePort: featherMap["trcHatHandshakePort"].(string), SecretsPort: featherMap["trcHatSecretsPort"].(string), HandshakeCode: featherMap["trcHatHandshakeCode"].(string), TLSConfig: featherTLSConfig, TapCreds: tapCreds}
			return featherAuth, nil
		} else {
			logger.Println("Feathering skipped.  Not available.")
			if _, ok := featherMap["trcHatSecretsPort"].(string); ok {
				featherAuth := &FeatherAuth{EncryptPass: "", EncryptSalt: "", HandshakePort: "", SecretsPort: featherMap["trcHatSecretsPort"].(string), HandshakeCode: "", TLSConfig: featherTLSConfig, TapCreds: tapCreds}
				return featherAuth, nil
			} else {
				logger.Println("Invalid format non string trcHatSecretsPort")
			}

		}

	} else {
		logger.Println("Feathering skipped.")
	}

	return nil, nil
}

func Memorize(driverConfig *config.DriverConfig, memorizeFields map[string]any, logger *log.Logger) {
	for key, value := range memorizeFields {
		switch key {
		case "trcHatSecretsPort":
			// Insecure things can be remembered here...
			logger.Println("EyeRemember: " + key)
			valuestring := value.(string)
			tap.TapEyeRemember(key, &valuestring)
		case "trcHatWantsFeathering":
			// Insecure things can be remembered here...
			logger.Println("EyeRemember: " + key)
			valuestring := value.(string)
			tap.TapEyeRemember(key, &valuestring)
		case "vaddress", "caddress":
			valuestring := value.(string)
			cap.TapFeather(key, &valuestring)
			logger.Println("Memorizing: " + key)
			cap.TapMemorize(key, &valuestring)
		case "tokenptr", "configroleptr", "wickerroleptr":
			key, _ = strings.CutSuffix(key, "ptr")
			cap.TapFeather(key, value.(*string))
			fallthrough
		case "ctokenptr", "kubeconfigptr", "pubroleptr":
			key, _ = strings.CutSuffix(key, "ptr")
			logger.Println("Memorizing: " + key)
			cap.TapMemorize(key, value.(*string))
		default:
			logger.Println("Skipping key: " + key)
		}
	}
}

func roleTokenInterceptor(tokens *cache.TokenCache, reloader *cache.TokenReloader) grpc.UnaryServerInterceptor {
	return roleTokenInterceptorWithMemorize(tokens, reloader, func(token, certToken *string) {
		cap.TapFeather("token", token)
		cap.TapMemorize("ctoken", certToken)
	})
}

func roleTokenInterceptorWithMemorize(tokens *cache.TokenCache, reloader *cache.TokenReloader, memorize func(*string, *string)) grpc.UnaryServerInterceptor {
	var mu sync.Mutex
	var memorizedToken, memorizedCertToken *string
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		var snapshot map[string]cache.TokenInfo
		now := time.Now()
		if tokens != nil {
			snapshot = tokens.GetTokens("token", "ctoken")
			token, cert := snapshot["token"], snapshot["ctoken"]
			valid := func(value cache.TokenInfo) bool {
				return value.Token != nil && *value.Token != "" &&
					(!value.ExpirationKnown || value.ExpiresAt.IsZero() || now.Before(value.ExpiresAt))
			}
			if valid(token) && valid(cert) &&
				(token.Token != memorizedToken || cert.Token != memorizedCertToken) {
				memorize(token.Token, cert.Token)
				memorizedToken, memorizedCertToken = token.Token, cert.Token
			}
		}
		response, err := handler(ctx, req)
		if err != nil || tokens == nil || reloader == nil || info.FullMethod != "/cap.Cap/Pense" {
			return response, err
		}
		request, requestOK := req.(*cap.PenseRequest)
		reply, responseOK := response.(*cap.PenseReply)
		if !requestOK || !responseOK || reply == nil || reply.Pense == "" ||
			reply.Pense == "...." || reply.Pense == "Pense undefined" {
			return response, err
		}
		if request.PenseIndex != "token" && request.PenseIndex != "ctoken" {
			return response, err
		}
		token, ok := snapshot[request.PenseIndex]
		if !ok || token.Token == nil || *token.Token == "" || !token.ExpirationKnown {
			return nil, status.Error(codes.Unavailable, "managed token expiration is unavailable")
		}
		if !token.ExpiresAt.IsZero() && !now.Before(token.ExpiresAt) {
			reloader.NotifyExpired(request.PenseIndex, token.Token, now)
			return nil, status.Error(codes.Unavailable, "managed token refresh is pending")
		}
		if reply.Pense != *token.Token {
			return nil, status.Error(codes.Unavailable, "managed token refresh is pending")
		}
		return response, nil
	}
}

// Things to make available to trusted agent.
func Start(driverConfig *config.DriverConfig, featherAuth *FeatherAuth, env string, logger *log.Logger, readyWg ...*sync.WaitGroup) error {
	logger.Println("Cap server.")
	if featherAuth == nil || featherAuth.TapCreds == nil {
		return errors.New("missing cap TLS credentials")
	}
	creds := featherAuth.TapCreds

	logger.Println("Cap creds.")

	netIpAddr := capauth.LoopBackAddr()

	if featherAuth != nil && (len(featherAuth.EncryptPass) > 0 || len(featherAuth.SecretsPort) > 0) {
		cap.TapInitCodeSaltGuard(saltyopts.BuildOptions.GetSaltyGuardian)
	}

	if featherAuth != nil && len(featherAuth.EncryptPass) > 0 {
		logger.Println("Feathering server.")
		var err error
		netIpAddr, err = capauth.TrcNetAddr()
		if err != nil {
			logger.Printf("Couldn't load ip: %v\n", err)
			return err
		}

		go cap.FeatherWithTLS(
			featherAuth.EncryptPass,
			featherAuth.EncryptSalt,
			fmt.Sprintf("%s:%s", netIpAddr, featherAuth.HandshakePort),
			featherAuth.HandshakeCode,
			featherAuth.TLSConfig,
			func(int, string) bool {
				return true
			},
		)
		logger.Println("Feathered server.")
	} else {
		logger.Println("Missing optional feather configuration.  trcsh virtual machine based service deployments will be disabled.")
	}

	if featherAuth != nil && len(featherAuth.SecretsPort) > 0 {
		logger.Println("Tapping server.")
		if featherAuth.TokenReloader != nil {
			go featherAuth.TokenReloader.Run(context.Background())
		}
		go cap.TapServer(fmt.Sprintf("%s:%s", netIpAddr, featherAuth.SecretsPort), grpc.Creds(creds),
			grpc.UnaryInterceptor(roleTokenInterceptor(featherAuth.RoleTokens, featherAuth.TokenReloader)))
		logger.Println("Server tapped.")
		if len(readyWg) > 0 && readyWg[0] != nil {
			readyWg[0].Done()
		}
	} else {
		logger.Println("Missing optional detailed feather configuration.  trcsh virtual machine based service deployments will be disabled.")
	}

	return nil
}
