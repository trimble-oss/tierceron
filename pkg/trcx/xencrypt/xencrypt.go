package xencryptopts

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/trimble-oss/tierceron/buildopts/xencryptopts"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	helperkv "github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"
)

func FieldValidator(fields string, secSection map[string]map[string]map[string]string, valSection map[string]map[string]map[string]string) error {
	valueFields := strings.Split(fields, ",")
	valFieldMap := map[string]bool{}
	for _, valueField := range valueFields {
		valFieldMap[valueField] = false
	}
	for valueField := range valFieldMap {
		for secretSectionMap := range secSection["super-secrets"] {
			if _, ok := secSection["super-secrets"][secretSectionMap][valueField]; ok {
				valFieldMap[valueField] = true
			}
		}

		for valueSection := range valSection["values"] {
			if _, ok := valSection["values"][valueSection][valueField]; ok {
				valFieldMap[valueField] = true
			}
		}
	}

	for valField, valFound := range valFieldMap {
		if valField != "encryptionSecret" && !valFound {
			return errors.New("This field does not exist in this seed file: " + valField)
		}
	}

	return nil
}

func loadSecretFromSecretStore(mod *helperkv.Modifier) (map[string]any, error) {
	region := "west"
	if len(mod.Regions) > 0 {
		// Chewbacca: Select a region intelligently.
		region = mod.Regions[0]
	}

	data, readErr := mod.ReadData(fmt.Sprintf("super-secrets/Index/TrcVault/regionId/%s/Database", region))
	if readErr != nil {
		return nil, readErr
	}
	if data == nil {
		return nil, errors.New("encryption secret could not be found")
	} else {
		if encrypSec, ok := data["dbencryptionSecret"].(string); ok && encrypSec != "" {
			if setEncryptErr := xencryptopts.BuildOptions.SetEncryptionSecret(encrypSec); setEncryptErr != nil {
				return nil, setEncryptErr
			}
		}
	}

	return map[string]any{}, nil
}

func SetEncryptionSecret(driverConfig *config.DriverConfig) error {
	_, err := setEncryptionSecret(driverConfig)
	return err
}

const encryptionSecretField = "encryptionSecret"

func setEncryptionSecret(driverConfig *config.DriverConfig) (*string, error) {
	if driverConfig.NoVault || slices.ContainsFunc(driverConfig.Trcxe, func(s string) bool {
		return slices.Contains(strings.Split(s, ","), encryptionSecretField)
	}) {
		var input, validateInput string
		fmt.Fprintf(os.Stderr, "Enter desired value for '%s': \n", encryptionSecretField)
		if _, err := fmt.Scanln(&input); err != nil {
			return nil, errors.New("could not read encryption secret")
		}
		fmt.Fprintf(os.Stderr, "Re-enter desired value for '%s': \n", encryptionSecretField)
		if _, err := fmt.Scanln(&validateInput); err != nil {
			return nil, errors.New("could not read encryption secret confirmation")
		}
		if validateInput != input {
			return nil, errors.New("Entered values for '" + encryptionSecretField + "' do not match, exiting...")
		}
		if setEncryptErr := xencryptopts.BuildOptions.SetEncryptionSecret(input); setEncryptErr != nil {
			fmt.Fprintf(os.Stderr, "Entering encryptionSecret directly not supported\n")
			return nil, setEncryptErr
		}
		return &input, nil
	} else {
		tokenName := fmt.Sprintf("config_token_%s", driverConfig.CoreConfig.EnvBasis)

		mod, modErr := helperkv.NewModifierFromCoreConfig(driverConfig.CoreConfig, tokenName, driverConfig.CoreConfig.Env, true)
		if modErr != nil {
			return nil, modErr
		}
		defer mod.Release()
		mod.Env = strings.Split(driverConfig.CoreConfig.Env, "_")[0]
		data, readErr := loadSecretFromSecretStore(mod)
		if readErr != nil {
			return nil, readErr
		}
		if data == nil {
			return nil, errors.New("encryption secret could not be found")
		}
	}
	return nil, nil
}

func GetEncryptors(secSection map[string]map[string]map[string]string) (map[string]any, error) {
	encryption := map[string]any{}
	encryptionList := []string{"salt", "initial_value"}
	for _, encryptionField := range encryptionList {
		for secretSectionMap := range secSection["super-secrets"] {
			if value, ok := secSection["super-secrets"][secretSectionMap][encryptionField]; ok {
				if value != "" {
					encryption[encryptionField] = value
				}
			}
		}
	}

	if ok, ok1 := encryption["salt"], encryption["initial_value"]; ok == nil || ok1 == nil {
		return nil, errors.New("could not find encryption values")
	}

	return encryption, nil
}

func CreateEncryptedReadMap(encryptedKeys string) map[string]any {
	encryptedMap := map[string]any{}
	encryptedKeysSplit := strings.SplitSeq(encryptedKeys, ",")

	for encryptedField := range encryptedKeysSplit {
		encryptedMap[encryptedField] = ""
	}

	return encryptedMap
}

func FieldReader(encryptedMap map[string]any, secSection map[string]map[string]map[string]string, valSection map[string]map[string]map[string]string, decryption map[string]any) error {
	for field := range encryptedMap {
		found := false
		for secretSectionMap := range secSection["super-secrets"] {
			if secretVal, ok := secSection["super-secrets"][secretSectionMap][field]; ok {
				decryptedVal, decryptErr := xencryptopts.BuildOptions.Decrypt(secretVal, decryption)
				if decryptErr != nil {
					return decryptErr
				}
				fmt.Fprintf(os.Stderr, "field: %s value: %s \n", field, decryptedVal)
				// secSection["super-secrets"][secretSectionMap][field] = Decrypt(secretVal, decryption)
				found = true
				continue
			}
		}
		if found {
			continue
		}

		for valueSectionMap := range valSection["values"] {
			if valueVal, ok := valSection["values"][valueSectionMap][field]; ok {
				decryptedVal, decryptErr := xencryptopts.BuildOptions.Decrypt(valueVal, decryption)
				if decryptErr != nil {
					return decryptErr
				}
				fmt.Fprintf(os.Stderr, "field: %s value: %s \n", field, decryptedVal)
				// valSection["values"][valueSectionMap][field] = Decrypt(valueVal, decryption)
				found = true
				continue
			}
		}
		if !found {
			return errors.New("Could not find encrypted field inside seed file.")
		}
	}
	return nil
}

func PromptUserForFields(fields string, encrypted string, encryption map[string]any) (map[string]any, map[string]any, error) {
	return promptUserForFields(fields, encrypted, encryption, nil)
}

func UpdateSeedFields(dc *config.DriverConfig, secrets, values map[string]map[string]map[string]string) error {
	confirmed, err := setEncryptionSecret(dc)
	if err != nil {
		return err
	}
	encryption, err := GetEncryptors(secrets)
	if err != nil {
		return err
	}
	if dc.Trcxr {
		return FieldReader(CreateEncryptedReadMap(dc.Trcxe[1]), secrets, values, encryption)
	}
	fields, encrypted, err := promptUserForFields(dc.Trcxe[0], dc.Trcxe[1], encryption, confirmed)
	if err != nil {
		return err
	}
	return FieldReplacer(fields, encrypted, secrets, values)
}

func promptUserForFields(fields string, encrypted string, encryption map[string]any, confirmed *string) (map[string]any, map[string]any, error) {
	fieldMap := map[string]any{}
	encryptedMap := map[string]any{}
	// Prompt user for desired value for fields
	// Prompt user for encrypted value 2x and validate they match.

	fieldSplit := strings.Split(fields, ",")
	encryptedSplit := strings.Split(encrypted, ",")

	for _, field := range fieldSplit {
		if !slices.Contains(encryptedSplit, field) {
			var input string
			fmt.Fprintf(os.Stderr, "Enter desired value for '%s': \n", field)
			fmt.Scanln(&input)
			fieldMap[field] = input
		}
	}

	salt, iv, newEncryptErr := xencryptopts.BuildOptions.MakeNewEncryption()
	if newEncryptErr != nil {
		return nil, nil, newEncryptErr
	}

	encryption["salt"] = salt
	encryption["initial_value"] = iv

	scanner := bufio.NewScanner(os.Stdin)
	for _, encryptedField := range encryptedSplit {
		var input string
		if encryptedField == encryptionSecretField && confirmed != nil {
			input = *confirmed
		} else {
			fmt.Fprintf(os.Stderr, "Enter desired value for '%s': \n", encryptedField)
			if !scanner.Scan() {
				return nil, nil, fmt.Errorf("could not read field %q", encryptedField)
			}
			input = scanner.Text()
			fmt.Fprintf(os.Stderr, "Re-enter desired value for '%s': \n", encryptedField)
			if !scanner.Scan() {
				return nil, nil, fmt.Errorf("could not read confirmation for field %q", encryptedField)
			}
			if scanner.Text() != input {
				return nil, nil, errors.New("Entered values for '" + encryptedField + "' do not match, exiting...")
			}
		}
		encryptedInput, encryptError := xencryptopts.BuildOptions.Encrypt(input, encryption)
		if encryptError != nil {
			return nil, nil, encryptError
		}
		encryptedMap[encryptedField] = encryptedInput
	}

	encryptedMap["salt"] = salt
	encryptedMap["initial_value"] = iv

	return fieldMap, encryptedMap, nil
}

func FieldReplacer(fieldMap map[string]any, encryptedMap map[string]any, secSection map[string]map[string]map[string]string, valSection map[string]map[string]map[string]string) error {
	for field, valueField := range fieldMap {
		found := false
		for secretSectionMap := range secSection["super-secrets"] {
			if _, ok := secSection["super-secrets"][secretSectionMap][field]; ok {
				secSection["super-secrets"][secretSectionMap][field] = valueField.(string)
				found = true
				continue
			}
		}

		if found {
			continue
		}

		for valueSectionMap := range valSection["values"] {
			if _, ok := valSection["values"][valueSectionMap][field]; ok {
				valSection["values"][valueSectionMap][field] = valueField.(string)
				continue
			}
		}
	}

	for field, valueField := range encryptedMap {
		found := false
		for secretSectionMap := range secSection["super-secrets"] {
			if _, ok := secSection["super-secrets"][secretSectionMap][field]; ok {
				secSection["super-secrets"][secretSectionMap][field] = valueField.(string)
				found = true
				continue
			}
		}
		if found {
			continue
		}

		for valueSectionMap := range valSection["values"] {
			if _, ok := valSection["values"][valueSectionMap][field]; ok {
				valSection["values"][valueSectionMap][field] = valueField.(string)
				continue
			}
		}
	}

	return nil
}
