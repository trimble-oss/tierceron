package cursorlib

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/hashicorp/go-hclog"
	kv "github.com/hashicorp/vault-plugin-secrets-kv"
	"github.com/hashicorp/vault/api"
	"github.com/hashicorp/vault/sdk/framework"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/sdk/plugin"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memonly"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	prod "github.com/trimble-oss/tierceron-core/v2/prod"
	"github.com/trimble-oss/tierceron/atrium/vestibulum/pluginutil"
	"github.com/trimble-oss/tierceron/atrium/vestibulum/trcshbase"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
	"github.com/trimble-oss/tierceron/buildopts/cursoropts"
	"github.com/trimble-oss/tierceron/pkg/capauth"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
)

var logger *log.Logger

func InitLogger(l *log.Logger) {
	logger = l
}

func ParseCursorFields(e *logical.StorageEntry, cursorSecretData *map[string]any, logger *log.Logger) error {
	logger.Println("ParseCursorFields")

	if e != nil {
		secretData := map[string]any{}
		decodeErr := e.DecodeJSON(&secretData)
		if decodeErr != nil {
			logger.Printf("ParseCursorFields parse failure: %s\n", decodeErr.Error())
			return decodeErr
		}
		for cursorField, cursorAttributes := range cursorFields {
			var secretFieldValue string
			var secretFieldValuePtr *string = nil
			tokenNameKey := cursorField
			logger.Printf("Cursor field: %s\n", cursorField)

			if cursorAttributes.KeepSecret {
				if _, ptrOk := secretData[cursorField].(*string); ptrOk {
					secretFieldValuePtr = secretData[cursorField].(*string)
					tokenNameKey = cursorField + "ptr"
				} else if _, strOk := secretData[cursorField].(string); strOk {
					secretFieldValue = secretData[cursorField].(string)
					secretFieldValuePtr = &secretFieldValue
					tokenNameKey = cursorField + "ptr"
				}
			} else {
				if _, strOk := secretData[cursorField].(string); strOk {
					secretFieldValue = secretData[cursorField].(string)
					(*cursorSecretData)[tokenNameKey] = secretFieldValue
				} else {
					logger.Printf("Skipping cursor field: %s\n", cursorField)
				}
			}
			if secretFieldValuePtr != nil {
				logger.Printf("Parse Cursor field: %s %d\n", cursorField, eUtils.RefLength(secretFieldValuePtr))

				if memonly.IsMemonly() {
					if err := memprotectopts.MemProtect(nil, secretFieldValuePtr); err != nil {
						return err
					}
				}
				(*cursorSecretData)[tokenNameKey] = secretFieldValuePtr
			} else {
				if cursorAttributes.KeepSecret {
					logger.Printf("Skipping cursor field: %s\n", cursorField)
					// This is kind of critical...
					return fmt.Errorf("missing required cursor field %s", cursorField)
				}
			}
		}
	}
	if len(*cursorSecretData) == 0 {
		logger.Println("ParseCursorFields complete no data")
		return errors.New("no data")
	}

	logger.Println("ParseCursorFields complete")
	vaddrCheck := ""
	if v, vOk := (*cursorSecretData)["vaddress"].(string); vOk {
		vaddrCheck = v
	}

	return pluginutil.ValidateVaddr(vaddrCheck, logger)
}

var (
	environments        []string = []string{"dev"}
	environmentsProd    []string = []string{"staging"}
	cursorFields        map[string]cursoropts.CursorFieldAttributes
	KvInitialize        func(context.Context, *logical.InitializationRequest) error
	curatorPluginConfig map[string]any
)

var kvRead framework.OperationFunc

var readFunc func(ctx context.Context, req *logical.Request, data *framework.FieldData) (*logical.Response, error) = func(ctx context.Context, req *logical.Request, data *framework.FieldData) (*logical.Response, error) {
	logger.Println("Read complete.")

	return &logical.Response{
		Data: map[string]any{
			"message": "Nice try.",
		},
	}, nil
}

var createUpdateFunc func(ctx context.Context, req *logical.Request, data *framework.FieldData) (*logical.Response, error) = func(ctx context.Context, req *logical.Request, data *framework.FieldData) (*logical.Response, error) {
	pluginName := cursoropts.BuildOptions.GetPluginName(true)
	logger.Printf("%s CreateUpdate\n", pluginName)

	// Check that some fields are given
	if len(req.Data) == 0 {
		// ctx.Done()
		return logical.ErrorResponse("missing data fields"), nil
	}

	response, err2 := PersistCursorFieldsToVault(ctx, req.Path, &req.Storage, logger)
	if err2 != nil {
		return response, err2
	}

	logger.Printf("%s CreateUpdate complete\n", pluginName)

	return &logical.Response{
		Data: map[string]any{
			"message": "Cursor updated",
		},
	}, nil
}

func PersistCursorFieldsToVault(ctx context.Context, key string, storage *logical.Storage, logger *log.Logger) (*logical.Response, error) {
	logger.Printf("PersistToVault\n")
	if key == "" {
		logger.Printf("PersistToVault missing path\n")
		return logical.ErrorResponse("missing path"), nil
	}

	tapMap := map[string]string{}
	for cursor, cursorAttributes := range cursorFields {
		if cursorAttributes.KeepSecret {
			if cursorPtr, ptrOk := curatorPluginConfig[fmt.Sprintf("%sptr", cursor)].(*string); ptrOk {
				tapMap[cursor] = *cursorPtr
			} else {
				logger.Printf("PersistToVault missed required coding for field %s\n", cursor)
			}
		} else {
			if _, strOk := curatorPluginConfig[cursor].(string); strOk {
				tapMap[cursor] = curatorPluginConfig[cursor].(string)
			} else {
				logger.Printf("PersistToVault missed required coding for field %s\n", cursor)
			}
		}
	}

	// JSON encode the data
	buf, err := json.Marshal(tapMap)
	if err != nil {
		// ctx.Done()
		logger.Printf("PersistToVault encode failure\n")
		return nil, fmt.Errorf("json encoding failed: %v", err)
	}

	// Write out a new key
	entry := &logical.StorageEntry{
		Key:   key,
		Value: buf,
	}
	if err := (*storage).Put(ctx, entry); err != nil {
		// ctx.Done()
		logger.Printf("PersistToVault write failure\n")
		return nil, fmt.Errorf("failed to write: %v", err)
	}
	logger.Printf("PersistToVault complete\n")

	return nil, nil
}

func GenerateSchema(fields map[string]cursoropts.CursorFieldAttributes) map[string]*framework.FieldSchema {
	schema := map[string]*framework.FieldSchema{}
	for key, value := range fields {
		schema[key] = &framework.FieldSchema{
			Type:        framework.TypeString,
			Description: value.Description,
		}
	}
	return schema
}

func refreshWickerRole(config map[string]any, query func() (*string, error)) error {
	role, err := query()
	if err != nil {
		return fmt.Errorf("retrieve wicker role from curator: %w", err)
	}
	if role == nil || *role == "" {
		return errors.New("curator returned an empty wicker role")
	}
	roleID, secretID, ok := strings.Cut(*role, ":")
	if !ok || roleID == "" || secretID == "" || strings.Contains(secretID, ":") {
		return errors.New("curator returned an invalid wicker role")
	}
	config["wickerroleptr"] = role
	return nil
}

func fetchCuratorTokens(query func(string) (*string, error)) (map[string]*string, error) {
	refreshed := make(map[string]*string, 2)
	for _, field := range []string{"token", "ctoken"} {
		value, err := query(field)
		if err != nil {
			return nil, fmt.Errorf("retrieve %s from curator: %w", field, err)
		}
		if value == nil || *value == "" || *value == "Pense undefined" || *value == "...." {
			return nil, fmt.Errorf("curator returned an invalid %s", field)
		}
		refreshed[field] = value
	}
	return refreshed, nil
}

func refreshCuratorTokens(config map[string]any, query func(string) (*string, error)) error {
	refreshed, err := fetchCuratorTokens(query)
	if err != nil {
		return err
	}
	for field, value := range refreshed {
		config[field+"ptr"] = value
	}
	return nil
}

func newCursorTokenCache(config map[string]any) (*cache.TokenCache, error) {
	token, tokenOK := config["tokenptr"].(*string)
	ctoken, certOK := config["ctokenptr"].(*string)
	if !tokenOK || !certOK {
		return nil, errors.New("missing cursor token pair")
	}
	tokens := cache.NewTokenCacheEmpty()
	if err := tokens.AddTokens(map[string]cache.TokenInfo{
		"token": {Token: token}, "ctoken": {Token: ctoken},
	}); err != nil {
		return nil, err
	}
	return tokens, nil
}

func refreshCursorTokensOnForbidden(vaultErr error, tokens *cache.TokenCache, query func(string) (*string, error)) (bool, error) {
	var responseErr *api.ResponseError
	if !errors.As(vaultErr, &responseErr) || responseErr.StatusCode != http.StatusForbidden {
		return false, nil
	}
	if tokens == nil {
		return true, errors.New("missing cursor token cache")
	}
	refreshed, err := fetchCuratorTokens(query)
	if err != nil {
		return true, err
	}
	if err := tokens.AddTokens(map[string]cache.TokenInfo{
		"token":  {Token: refreshed["token"]},
		"ctoken": {Token: refreshed["ctoken"]},
	}); err != nil {
		return true, err
	}
	return true, nil
}

func GetCursorPluginOpts(pluginName string, tlsProviderFunc func() (*tls.Config, error)) *plugin.ServeOpts {
	return &plugin.ServeOpts{
		BackendFactoryFunc: func(ctx context.Context, config *logical.BackendConfig) (logical.Backend, error) {
			// Access backend configuration if needed
			fmt.Fprintln(os.Stderr, "Backend configuration:", config)

			bkv, err := kv.Factory(ctx, config)
			if err != nil {
				return nil, err
			}
			KvInitialize = bkv.(*kv.PassthroughBackend).InitializeFunc
			cursorFields = cursoropts.BuildOptions.GetCursorFields()

			kvRead = bkv.(*kv.PassthroughBackend).Paths[0].Callbacks[logical.ReadOperation]
			bkv.(*kv.PassthroughBackend).Paths[0].Callbacks[logical.ReadOperation] = readFunc
			bkv.(*kv.PassthroughBackend).InitializeFunc = func(ctx context.Context, req *logical.InitializationRequest) error {
				logger.Println("TrcCursorInitialize init begun.")
				queuedEnvironments := environments
				if prod.IsProd() {
					queuedEnvironments = environmentsProd
				}

				trcshDriverConfig, err := trcshbase.TrcshInitConfig(nil, queuedEnvironments[0], "", "", true, true, false, nil, false, logger)
				eUtils.CheckError(&coreconfig.CoreConfig{
					ExitOnFailure: true,
					Log:           logger,
				}, err, true)

				// Get common configs for deployer class of plugin.
				curatorPluginConfig = coreopts.BuildOptions.InitPluginConfig(curatorPluginConfig)

				var curatorEnv string = ""
				forceReload := false
			recover_bad_configs:
				// Read in existing vault data from all existing environments on startup...
				for _, env := range queuedEnvironments {
					logger.Println("Processing env: " + env)
					curatorEnv = env
					tokenData, sgErr := req.Storage.Get(ctx, env)

					if sgErr != nil || tokenData == nil || forceReload {
						if sgErr != nil {
							logger.Println("Missing configuration data for env: " + env + " error: " + sgErr.Error())
						} else {
							logger.Println("Missing configuration data for env: " + env)
						}
						// Get secrets from curator.
						logger.Printf("Field loading begun.\n")
						if err := refreshCuratorTokens(curatorPluginConfig, func(field string) (*string, error) {
							return capauth.PenseQuery(trcshDriverConfig, cursoropts.BuildOptions.GetCapCuratorPath(), field)
						}); err != nil {
							return err
						}
						for cursorField := range cursorFields {
							if cursorField == "token" || cursorField == "ctoken" {
								continue
							}
							if cursorField == "wickerrole" {
								if err := refreshWickerRole(curatorPluginConfig, func() (*string, error) {
									return capauth.PenseQuery(trcshDriverConfig, cursoropts.BuildOptions.GetCapCuratorPath(), "wickerrole")
								}); err != nil {
									return err
								}
								continue
							}
							secretFieldValue, err := capauth.PenseQuery(trcshDriverConfig, cursoropts.BuildOptions.GetCapCuratorPath(), cursorField)
							if err != nil {
								logger.Printf("Failed to retrieve wanted key: %s error: %s\n", cursorField, err.Error())
								continue
							}
							logger.Printf("Loading field: %s %d\n", cursorField, eUtils.RefLength(secretFieldValue))
							switch cursorField {
							case "vaddress", "caddress":
								curatorPluginConfig[cursorField] = *secretFieldValue
							default:
								curatorPluginConfig[fmt.Sprintf("%sptr", cursorField)] = secretFieldValue
							}
						}
						logger.Printf("Field loading complete.\n")
						if _, err := PersistCursorFieldsToVault(ctx, env, &req.Storage, logger); err != nil {
							return fmt.Errorf("persist curator credentials: %w", err)
						}
						forceReload = false
					} else {
						ptError := ParseCursorFields(tokenData, &curatorPluginConfig, logger)

						if ptError != nil {
							logger.Println("Bad configuration data for env: " + env + " error: " + ptError.Error())
							forceReload = true
							goto recover_bad_configs
						}
						if err := refreshCuratorTokens(curatorPluginConfig, func(field string) (*string, error) {
							return capauth.PenseQuery(trcshDriverConfig, cursoropts.BuildOptions.GetCapCuratorPath(), field)
						}); err != nil {
							return err
						}
						if _, needsWicker := cursorFields["wickerrole"]; needsWicker {
							if err := refreshWickerRole(curatorPluginConfig, func() (*string, error) {
								return capauth.PenseQuery(trcshDriverConfig, cursoropts.BuildOptions.GetCapCuratorPath(), "wickerrole")
							}); err != nil {
								return err
							}
						}
						if _, err := PersistCursorFieldsToVault(ctx, env, &req.Storage, logger); err != nil {
							return fmt.Errorf("persist refreshed curator credentials: %w", err)
						}
					}
				}
				logger.Println("Plugin config complete.")

				// Clean up tap
				e := os.Remove(fmt.Sprintf("%strcsnap.sock", cursoropts.BuildOptions.GetCapPath()))
				if e != nil {
					logger.Println("Unable to refresh socket.  Uneccessary.")
				}

				// Establish tap and feather.
				initErr := pluginutil.PluginTapFeatherInit(trcshDriverConfig, curatorPluginConfig)
				if initErr != nil {
					logger.Printf("Missing config for env: %s error: %s\n", curatorEnv, initErr.Error())
				}
				// TrcshStats init goes here...
				statInitErr := StatServerInit(trcshDriverConfig, curatorPluginConfig)
				if statInitErr != nil {
					logger.Printf("Unable to initialize stat server: %s\n", statInitErr)
				}

				logger.Println("TrcCursorInitialize complete.")

				if KvInitialize != nil {
					logger.Println("Entering KvInitialize...")
					return KvInitialize(ctx, req)
				}

				return nil
			}

			bkv.(*kv.PassthroughBackend).Paths = []*framework.Path{
				{
					Pattern:         "(dev|QA|staging|prod)",
					HelpSynopsis:    "Configure an access token.",
					HelpDescription: "Use this endpoint to configure the auth tokens required by trcvault.",

					Fields: GenerateSchema(cursorFields),
					Callbacks: map[logical.Operation]framework.OperationFunc{
						logical.ReadOperation:   bkv.(*kv.PassthroughBackend).Paths[0].Callbacks[logical.ReadOperation],
						logical.CreateOperation: createUpdateFunc,
						logical.UpdateOperation: createUpdateFunc,
					},
				},
			}
			if err != nil {
				logger.Printf("%s had an error: %v", pluginName, err.Error())
			}

			return bkv, err
		},
		TLSProviderFunc: tlsProviderFunc,
		Logger: hclog.New(&hclog.LoggerOptions{
			Level:      hclog.Trace,
			Output:     logger.Writer(),
			JSONFormat: false,
		}),
	}
}
