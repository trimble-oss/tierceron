package util

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/memonly"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	helperkv "github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"

	"gopkg.in/yaml.v2"

	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	vcutils "github.com/trimble-oss/tierceron/pkg/cli/trcconfigbase/utils"
	"github.com/trimble-oss/tierceron/pkg/trcx/extract"
	"github.com/trimble-oss/tierceron/pkg/trcx/xutil"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	il "github.com/trimble-oss/tierceron/pkg/trcinit/initlib"
)

type (
	ProcessFlowConfig     func(pluginEnvConfig map[string]any) map[string]any
	ProcessFlowInitConfig func(flowMachineInitContext *flowcore.FlowMachineInitContext, pluginConfig map[string]any, logger *log.Logger) error
	BootFlowMachineFunc   func(flowMachineInitContext *flowcore.FlowMachineInitContext, driverConfig *config.DriverConfig, pluginConfig map[string]any, logger *log.Logger) (any, error)
)

// Unused/deprecated
func GetLocalVaultHost(withPort bool, vaultHostChan chan string, vaultLookupErrChan chan error, logger *log.Logger) {
	vaultHost := "https://"
	vaultErr := errors.New("no usable local vault found")
	// Dev machines.
	vaultHost = vaultHost + "127.0.0.1"
	vaultHostChan <- vaultHost
	logger.Println("Init stage 1 success.")
	vaultErr = nil

	if vaultErr != nil {
		vaultLookupErrChan <- vaultErr
	}
}

func GetJSONFromClientByGet(config *coreconfig.CoreConfig, httpClient *http.Client, headers map[string]string, address string, body io.Reader) (map[string]any, int, error) {
	var jsonData map[string]any
	request, err := http.NewRequest("GET", address, body)
	if err != nil {
		eUtils.LogErrorObject(config, err, false)
		return nil, 0, err
	}
	for headerkey, headervalue := range headers {
		if memonly.IsMemonly() && (strings.EqualFold(headerkey, "Authorization") || strings.EqualFold(headerkey, "X-Vault-Token")) {
			if err := memprotectopts.MemProtect(nil, &headervalue); err != nil {
				return nil, 0, err
			}
		}
		request.Header.Set(headerkey, headervalue)
	}
	// request.Header.Set("Accept", "application/json")
	// request.Header.Set("Content-Type", "application/json")
	response, err := httpClient.Do(request)
	if err != nil {
		eUtils.LogErrorObject(config, err, false)
		if response != nil {
			return nil, response.StatusCode, err
		}
		return nil, 0, err
	}
	if response.Body != nil {
		defer response.Body.Close()
	}

	switch response.StatusCode {
	case http.StatusOK:
		jsonDataFromHttp, err := io.ReadAll(response.Body)
		if err != nil {
			return nil, response.StatusCode, err
		}

		err = json.Unmarshal([]byte(jsonDataFromHttp), &jsonData)
		if err != nil {
			eUtils.LogErrorObject(config, err, false)
		}

		return jsonData, response.StatusCode, nil
	case http.StatusNoContent:
		return jsonData, response.StatusCode, nil
	}

	return nil, response.StatusCode, errors.New("http status failure")
}

func GetJSONFromClientByPost(config *coreconfig.CoreConfig, httpClient *http.Client, headers map[string]string, address string, body io.Reader) (map[string]any, int, error) {
	var jsonData map[string]any
	request, err := http.NewRequest("POST", address, body)
	if err != nil {
		eUtils.LogErrorObject(config, err, false)
		return nil, 0, err
	}
	for headerkey, headervalue := range headers {
		if memonly.IsMemonly() && (strings.EqualFold(headerkey, "Authorization") || strings.EqualFold(headerkey, "X-Vault-Token")) {
			if err := memprotectopts.MemProtect(nil, &headervalue); err != nil {
				return nil, 0, err
			}
		}
		request.Header.Set(headerkey, headervalue)
	}
	// request.Header.Set("Accept", "application/json")
	// request.Header.Set("Content-Type", "application/json")
	response, err := httpClient.Do(request)
	if err != nil {
		if response != nil {
			return nil, response.StatusCode, err
		} else {
			return nil, 204, err
		}
	}
	if response.Body != nil {
		defer response.Body.Close()
	}

	switch response.StatusCode {
	case http.StatusUnauthorized:
		return nil, response.StatusCode, fmt.Errorf("http auth failure: %d", response.StatusCode)
	case http.StatusOK:
		var jsonDataFromHttp []byte
		var lockedTokens map[string]string
		tokenKeys := []string{"access_token", "refresh_token", "id_token"}
		if memonly.IsMemonly() {
			// Obtain locked memory first; token bytes are received directly
			// into protected storage and never land in unprotected memory.
			jsonDataFromHttp, err = memprotectopts.LockedReadAll(response.Body)
			if err == nil {
				// Pull tokens out of the locked body and redact them so the
				// unmarshal below cannot copy them to unprotected memory.
				lockedTokens, err = memprotectopts.ExtractLockedStrings(jsonDataFromHttp, tokenKeys...)
				if err != nil {
					memprotectopts.LockedFree(jsonDataFromHttp)
				}
			}
		} else {
			jsonDataFromHttp, err = io.ReadAll(response.Body)
		}
		if err != nil {
			eUtils.LogErrorObject(config, err, false)
			return nil, response.StatusCode, err
		}

		err = json.Unmarshal(jsonDataFromHttp, &jsonData)
		if memonly.IsMemonly() {
			if freeErr := memprotectopts.LockedFree(jsonDataFromHttp); freeErr != nil {
				// Content is already erased; releasing failed, keep going.
				eUtils.LogErrorObject(config, freeErr, false)
			}
		}
		if err != nil {
			eUtils.LogErrorObject(config, err, false)
			return nil, response.StatusCode, err
		}
		if memonly.IsMemonly() {
			for key, lockedToken := range lockedTokens {
				jsonData[key] = lockedToken
			}
			for _, key := range tokenKeys {
				if _, extracted := lockedTokens[key]; extracted {
					continue
				}
				// Protect any value not handled by locked extraction. Its
				// decoded source may already be shared and cannot be erased.
				if token, ok := jsonData[key].(string); ok {
					if err := memprotectopts.MemProtect(nil, &token); err != nil {
						return nil, response.StatusCode, err
					}
					jsonData[key] = token
				}
			}
		}

		return jsonData, response.StatusCode, nil
	}
	return nil, response.StatusCode, fmt.Errorf("http status failure: %d", response.StatusCode)
}

func LoadBaseTemplate(driverConfig *config.DriverConfig, templateResult *extract.TemplateResultData, goMod *helperkv.Modifier, project string, service string, templatePath string) error {
	templateResult.ValueSection = map[string]map[string]map[string]string{}
	templateResult.ValueSection["values"] = map[string]map[string]string{}

	templateResult.SecretSection = map[string]map[string]map[string]string{}
	templateResult.SecretSection["super-secrets"] = map[string]map[string]string{}

	var cds *vcutils.ConfigDataStore
	commonPaths := make([]string, 1)
	if goMod != nil {
		cds = new(vcutils.ConfigDataStore)
		goMod.Version = goMod.Version + "***X-Mode"
		servicePath := fmt.Sprintf("%s/%s", service, service)
		cds.Init(driverConfig.CoreConfig, goMod, true, true, project, false, commonPaths, servicePath) // CommonPaths = "" - empty - not needed for tenant config
	}

	var errSeed error
	_, _, _, templateResult.TemplateDepth, errSeed = extract.ToSeed(
		driverConfig, goMod,
		cds,
		templatePath,
		project,
		service,
		true,
		&templateResult.InterfaceTemplateSection,
		&templateResult.ValueSection,
		&templateResult.SecretSection,
	)

	return errSeed
}

func SeedVaultById(driverConfig *config.DriverConfig, goMod *helperkv.Modifier, service string, addressPtr *string, tokenPtr *string, baseTemplate *extract.TemplateResultData, tableData map[string]any, indexPath string, project string) error {
	return SeedVaultByIdWithOptions(driverConfig, goMod, service, addressPtr, tokenPtr, baseTemplate, tableData, indexPath, project, SeedVaultOptions{})
}

type SeedVaultOptions struct {
	SkipTemplates bool
}

func SeedVaultByIdWithOptions(driverConfig *config.DriverConfig, goMod *helperkv.Modifier, service string, addressPtr *string, tokenPtr *string, baseTemplate *extract.TemplateResultData, tableData map[string]any, indexPath string, project string, options SeedVaultOptions) error {
	// Copy the base template
	templateResult := *baseTemplate
	valueCombinedSection := map[string]map[string]map[string]string{}
	valueCombinedSection["values"] = map[string]map[string]string{}

	secretCombinedSection := map[string]map[string]map[string]string{}
	secretCombinedSection["super-secrets"] = map[string]map[string]string{}

	// Declare local variables
	templateCombinedSection := map[string]any{}
	sliceTemplateSection := []any{}
	sliceValueSection := []map[string]map[string]map[string]string{}
	sliceSecretSection := []map[string]map[string]map[string]string{}
	for key, value := range tableData {
		if _, ok := templateResult.SecretSection["super-secrets"][service][key]; ok {
			if valueString, sOk := value.(string); sOk {
				templateResult.SecretSection["super-secrets"][service][key] = valueString
			} else if iValue, iOk := value.(int64); iOk {
				templateResult.SecretSection["super-secrets"][service][key] = fmt.Sprintf("%d", iValue)
			} else if i8Value, i8Ok := value.(int8); i8Ok {
				templateResult.SecretSection["super-secrets"][service][key] = fmt.Sprintf("%d", i8Value)
			} else if tValue, tOk := value.(time.Time); tOk {
				templateResult.SecretSection["super-secrets"][service][key] = tValue.String()
			} else {
				if value != nil {
					templateResult.SecretSection["super-secrets"][service][key] = fmt.Sprintf("%v", value)
				} else {
					templateResult.SecretSection["super-secrets"][service][key] = ""
				}
			}
		}
	}
	for key, value := range tableData {
		if _, ok := templateResult.ValueSection["values"][service][key]; ok {
			if valueString, sOk := value.(string); sOk {
				templateResult.ValueSection["values"][service][key] = valueString
			} else if iValue, iOk := value.(int64); iOk {
				templateResult.ValueSection["values"][service][key] = fmt.Sprintf("%d", iValue)
			} else if i8Value, i8Ok := value.(int8); i8Ok {
				templateResult.ValueSection["values"][service][key] = fmt.Sprintf("%d", i8Value)
			} else if tValue, tOk := value.(time.Time); tOk {
				templateResult.ValueSection["values"][service][key] = tValue.String()
			} else {
				if value != nil {
					templateResult.ValueSection["values"][service][key] = fmt.Sprintf("%v", value)
				} else {
					templateResult.ValueSection["values"][service][key] = ""
				}
			}
		}
	}
	maxDepth := templateResult.TemplateDepth
	// Combine values of slice

	sliceValueSection = append(sliceValueSection, templateResult.ValueSection)
	sliceSecretSection = append(sliceSecretSection, templateResult.SecretSection)

	xutil.CombineSection(driverConfig.CoreConfig, sliceValueSection, -1, valueCombinedSection)
	xutil.CombineSection(driverConfig.CoreConfig, sliceSecretSection, -1, secretCombinedSection)

	var templateData string
	if !options.SkipTemplates {
		sliceTemplateSection = append(sliceTemplateSection, templateResult.InterfaceTemplateSection)
		xutil.CombineSection(driverConfig.CoreConfig, sliceTemplateSection, maxDepth, templateCombinedSection)
		template, err := yaml.Marshal(templateCombinedSection)
		if err != nil {
			return err
		}
		templateData = strings.ReplaceAll(string(template), "'", "")
	}
	value, errV := yaml.Marshal(valueCombinedSection)
	secret, errS := yaml.Marshal(secretCombinedSection)

	if errV != nil {
		return errV
	}

	if errS != nil {
		return errS
	}
	seedData := templateData + "\n\n\n" + string(value) + "\n\n\n" + string(secret) + "\n\n\n"
	// VaultX Section Ends
	// VaultInit Section Begins
	if strings.Contains(indexPath, "/PublicIndex/") {
		driverConfig.ServicesWanted = []string{""}
		driverConfig.CoreConfig.WantCerts = false
		il.SeedVaultFromData(driverConfig, indexPath, []byte(seedData))
	} else {
		driverConfig.ServicesWanted = []string{service}
		driverConfig.CoreConfig.WantCerts = false
		il.SeedVaultFromData(driverConfig, "Index/"+project+indexPath, []byte(seedData))
	}
	return nil
}

func GetPluginToolConfig(driverConfig *config.DriverConfig, mod *helperkv.Modifier, pluginConfig map[string]any, defineService bool) (map[string]any, error) {
	driverConfig.CoreConfig.Log.Println("GetPluginToolConfig begin processing plugins.")
	// templatePaths
	indexFound := false
	templatePaths := pluginConfig["templatePath"].([]string)

	driverConfig.CoreConfig.Log.Println("GetPluginToolConfig reading base configurations.")
	tempEnv := mod.Env
	envParts := strings.Split(mod.Env, "-")
	mod.Env = envParts[0]
	pluginToolConfig, err := mod.ReadData("super-secrets/Restricted/PluginTool/config")
	defer func(m *helperkv.Modifier, e string) {
		m.Env = e
	}(mod, tempEnv)

	if err != nil {
		driverConfig.CoreConfig.Log.Println("GetPluginToolConfig errored with missing base PluginTool configurations.")
		return nil, err
	} else {
		if len(pluginToolConfig) == 0 {
			driverConfig.CoreConfig.Log.Println("GetPluginToolConfig empty base PluginTool configurations.")
			return nil, errors.New("Tierceron plugin management presently not configured for env: " + mod.Env)
		}
	}
	pluginEnvConfigClone := make(map[string]any)

	for k, v := range pluginToolConfig {
		if _, okStr := v.(string); okStr {
			v2 := strings.Clone(v.(string))
			// Keep the protected configuration independent of the source.
			if err := memprotectopts.MemProtectMove(nil, &v2); err != nil {
				return nil, err
			}
			pluginEnvConfigClone[k] = v2
		} else {
			// Safe to share...
			pluginEnvConfigClone[k] = v
		}
	}

	for k, v := range pluginConfig {
		if _, okStr := v.(string); okStr {
			v2 := strings.Clone(v.(string))
			if err := memprotectopts.MemProtectMove(nil, &v2); err != nil {
				return nil, err
			}
			pluginEnvConfigClone[k] = v2
		} else {
			// Safe to share...
			pluginEnvConfigClone[k] = v
		}
	}

	var ptc1 map[string]any

	driverConfig.CoreConfig.Log.Println("GetPluginToolConfig loading plugin data.")
	for _, templatePath := range templatePaths {
		project, service, _, _ := eUtils.GetProjectService(nil, templatePath)
		driverConfig.CoreConfig.Log.Println("GetPluginToolConfig project: " + project + " plugin: " + driverConfig.SubSectionValue + " service: " + service)

		if pluginPath, pathOk := pluginToolConfig["pluginpath"]; pathOk && len(pluginPath.(string)) != 0 {
			mod.SectionPath = "super-secrets/Index/" + project + pluginPath.(string) + driverConfig.SubSectionValue + "/" + service
		} else {
			mod.SectionPath = "super-secrets/Index/" + project + "/trcplugin/" + driverConfig.SubSectionValue + "/" + service
		}
		ptc1, err = mod.ReadData(mod.SectionPath)

		pluginToolConfig["pluginpath"] = mod.SectionPath
		if err != nil || ptc1 == nil {
			driverConfig.CoreConfig.Log.Println("No data found for project: " + project + " plugin: " + driverConfig.SubSectionValue + " service: " + service)
			continue
		}
		indexFound = true

		for k, v := range ptc1 {
			if _, okStr := v.(string); okStr {
				v2 := strings.Clone(v.(string))
				if err := memprotectopts.MemProtectMove(nil, &v2); err != nil {
					return nil, err
				}
				pluginEnvConfigClone[k] = v2
			} else {
				// Safe to share...
				pluginEnvConfigClone[k] = v
			}
		}

		break
	}
	mod.SectionPath = ""
	driverConfig.CoreConfig.Log.Println("GetPluginToolConfig plugin data load process complete.")
	mod.Env = tempEnv

	if len(pluginEnvConfigClone) == 0 {
		driverConfig.CoreConfig.Log.Println("No data found for plugin.")
		if err == nil {
			err = errors.New("no data and unexpected error")
		}
		return pluginEnvConfigClone, err
	} else if !indexFound {
		if defineService {
			pluginEnvConfigClone["pluginpath"] = pluginToolConfig["pluginpath"]
		}
		return pluginEnvConfigClone, nil
	} else {
		if _, ok := pluginEnvConfigClone["trcplugin"]; ok {
			if strings.ContainsAny(pluginEnvConfigClone["trcplugin"].(string), "~/") {
				err = errors.New("Invalid plugin configuration: " + pluginEnvConfigClone["trcplugin"].(string))
				return nil, err
			}
		}
		if defineService {
			pluginEnvConfigClone["pluginpath"] = pluginToolConfig["pluginpath"]
		}
	}
	driverConfig.CoreConfig.Log.Println("GetPluginToolConfig end processing plugins.")

	return pluginEnvConfigClone, nil
}

func UncompressZipFile(filePath string) (bool, []error) {
	errorList := []error{}
	// Open zip archive
	r, readErr := zip.OpenReader(filePath)
	if readErr != nil {
		fmt.Fprintln(os.Stderr, "Could not open zip file -  "+readErr.Error())
		errorList = append(errorList, readErr)
	}
	defer r.Close()

	// Range archive
	for _, f := range r.File {
		// GOOD: Check that path does not contain ".." before using it - must be absolute path.
		if strings.Contains(f.Name, "..") {
			fmt.Fprintln(os.Stderr, "Path must be absolute in archive - "+f.Name+".")
			errorList = append(errorList, fmt.Errorf("path must be absolute in archive - %s", f.Name))
			return false, errorList
		}
		rc, openErr := f.Open()
		if openErr != nil {
			fmt.Fprintln(os.Stderr, "Could not open file inside archive - "+f.Name+" - "+openErr.Error())
			errorList = append(errorList, openErr)
		}
		defer rc.Close()
		pathParts := strings.Split(filePath, ".")
		rootPath := pathParts[0]

		newFilePath := fmt.Sprintf("%s%c%s", rootPath, filepath.Separator, f.Name)

		// if we have a directory we have to create it
		if f.FileInfo().IsDir() {
			dirErr := os.MkdirAll(newFilePath, 0o700)
			if dirErr != nil {
				fmt.Fprintln(os.Stderr, "Could not create directory  - "+dirErr.Error())
				errorList = append(errorList, dirErr)
			}
			// we can go to next iteration
			continue
		}

		dir := filepath.Dir(newFilePath)
		if dir != "." {
			dirErr := os.MkdirAll(dir, 0o700)
			if dirErr != nil {
				fmt.Fprintln(os.Stderr, "Could not create directory  - "+dirErr.Error())
				errorList = append(errorList, dirErr)
			}
		}

		// create new uncompressed file if not directory
		uncompressedFile, createErr := os.Create(newFilePath)
		if createErr != nil {
			fmt.Fprintln(os.Stderr, "Could not open create uncompressed file - "+createErr.Error())
			errorList = append(errorList, createErr)
		}
		_, uncompressErr := io.Copy(uncompressedFile, rc)
		if uncompressErr != nil {
			fmt.Fprintln(os.Stderr, "Could not copy uncompressed file into directory - "+uncompressErr.Error())
			errorList = append(errorList, uncompressErr)
		}
	}

	if len(errorList) == 0 {
		return true, nil
	} else {
		return false, errorList
	}
}

func Sanitize(input any) string {
	if input == nil {
		return ""
	}
	return strings.ReplaceAll(input.(string), "\n", "")
}
