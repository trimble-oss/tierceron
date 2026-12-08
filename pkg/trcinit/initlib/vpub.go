package initlib

import (
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/template/parse"

	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/kernelopts"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
	helperkv "github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"
)

// followTemplateSymlinks reports whether template traversal resolves symlinks.
// The trcshz kernel runs against restricted or in-memory filesystems where
// resolving symlinks is unsupported, so it retains the legacy traversal there.
func followTemplateSymlinks() bool {
	return kernelopts.BuildOptions == nil || kernelopts.BuildOptions.IsKernelZ == nil || !kernelopts.BuildOptions.IsKernelZ()
}

func UploadTemplateDirectory(tfmContext flowcore.FlowMachineContext, config *coreconfig.CoreConfig, mod *helperkv.Modifier, dirName string, templateFilter *string) ([]string, error) {
	return uploadTemplateDirectory(tfmContext, config, mod, dirName, templateFilter, false)
}

// UploadTemplateDirectoryWithMappingRepair opts into restoring conventional
// bindings for missing template parents without changing existing bindings.
func UploadTemplateDirectoryWithMappingRepair(tfmContext flowcore.FlowMachineContext, config *coreconfig.CoreConfig, mod *helperkv.Modifier, dirName string, templateFilter *string) ([]string, error) {
	return uploadTemplateDirectory(tfmContext, config, mod, dirName, templateFilter, true)
}

func uploadTemplateDirectory(tfmContext flowcore.FlowMachineContext, config *coreconfig.CoreConfig, mod *helperkv.Modifier, dirName string, templateFilter *string, repairMappings bool) ([]string, error) {
	active := make(map[string]bool)
	if followTemplateSymlinks() {
		if _, err := enterTemplateDirectory(dirName, active); err != nil {
			return nil, err
		}
	}
	dirs, err := os.ReadDir(dirName)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Read directory couldn't be completed.")
		return nil, err
	}

	// Parse each subdirectory as a service name
	for _, subDir := range dirs {
		if templateFilter != nil && len(*templateFilter) != 0 && !strings.HasPrefix(*templateFilter, subDir.Name()) {
			continue
		}
		pathName := dirName + "/" + subDir.Name()
		isDir, err := templateEntryIsDir(pathName, subDir)
		if err != nil {
			return nil, err
		}
		if isDir {
			warn, err := uploadTemplates(tfmContext, config, mod, pathName, templateFilter, active, repairMappings)
			if err != nil || len(warn) > 0 {
				fmt.Fprintf(os.Stderr, "Upload templates couldn't be completed. %v", err)
				return warn, err
			}
		}
	}
	return nil, nil
}

func UploadTemplates(tfmContext flowcore.FlowMachineContext, config *coreconfig.CoreConfig, mod *helperkv.Modifier, dirName string, templateFilter *string) ([]string, error) {
	return uploadTemplates(tfmContext, config, mod, dirName, templateFilter, make(map[string]bool), false)
}

func templateEntryIsDir(path string, entry fs.DirEntry) (bool, error) {
	if entry.Type()&os.ModeSymlink == 0 || !followTemplateSymlinks() {
		return entry.IsDir(), nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("resolve template symlink %s: %w", path, err)
	}
	return info.IsDir(), nil
}

func enterTemplateDirectory(dirName string, active map[string]bool) (string, error) {
	path, err := filepath.Abs(dirName)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve template directory %s: %w", dirName, err)
	}
	if active[path] {
		return "", fmt.Errorf("template directory symlink cycle at %s", dirName)
	}
	active[path] = true
	return path, nil
}

func uploadTemplates(tfmContext flowcore.FlowMachineContext, config *coreconfig.CoreConfig, mod *helperkv.Modifier, dirName string, templateFilter *string, active map[string]bool, repairMappings bool) ([]string, error) {
	if followTemplateSymlinks() {
		path, err := enterTemplateDirectory(dirName, active)
		if err != nil {
			return nil, err
		}
		defer delete(active, path)
	}

	// Open directory
	files, err := os.ReadDir(dirName)
	if err != nil {
		return nil, err
	}

	// Use name of containing directory as the template subdirectory
	splitDir := strings.SplitAfterN(dirName, "/", 2)
	subDir := splitDir[len(splitDir)-1]

	// Parse through files
	for _, file := range files {
		// Extract extension and name
		templateSubDir := dirName + "/" + file.Name()
		isDir, err := templateEntryIsDir(templateSubDir, file)
		if err != nil {
			return nil, err
		}
		if isDir { // Recurse folders
			if templateFilter == nil || strings.Contains(templateSubDir, *templateFilter) {
				warn, err := uploadTemplates(tfmContext, config, mod, templateSubDir, templateFilter, active, repairMappings)
				if err != nil || len(warn) > 0 {
					return warn, err
				}
			}
			continue
		}
		ext := filepath.Ext(file.Name())
		name := file.Name()
		name = name[0 : len(name)-len(ext)] // Truncate extension

		if ext == ".tmpl" { // Only upload template files
			if config != nil && config.IsShell {
				config.Log.Printf("Found template file %s for %s\n", file.Name(), mod.Env)
			} else {
				fmt.Fprintf(os.Stderr, "Found template file %s for %s\n", file.Name(), mod.Env)
				if config != nil {
					config.Log.Printf("Found template file %s for %s\n", file.Name(), mod.Env)
				}
			}

			// Separate name and extension one more time for saving to vault
			innerExt := filepath.Ext(name)
			if strings.HasPrefix(name, ".") && !strings.Contains(name[1:], ".") {
				// .env.tmpl → vault key ".env", output ext ".env"
				ext = name
			} else if innerExt != "" {
				ext = innerExt
				name = name[0 : len(name)-len(innerExt)]
			}
			config.Log.Printf("dirName: %s\n", dirName)
			config.Log.Printf("file name: %s\n", file.Name())
			// Extract values
			extractedValues, err := eUtils.Parse(dirName+"/"+file.Name(), subDir, name)
			if err != nil {
				return nil, err
			}

			fileBytes, err := os.ReadFile(dirName + "/" + file.Name())
			if err != nil {
				return nil, err
			}

			dirSplit := strings.Split(subDir, "/")
			if len(dirSplit) >= 2 {
				project, _, _, _ := coreopts.BuildOptions.FindIndexForService(tfmContext, dirSplit[0], dirSplit[1])
				if project != "" && strings.Contains(string(fileBytes), "{or") {
					fmt.Fprintf(os.Stderr, "Cannot have an indexed template with default values for or %s for %s \n", file.Name(), mod.Env)
					return nil, nil
				}
			}

			// Construct template path for vault
			templatePath := "templates/" + subDir + "/" + name + "/template-file"
			config.Log.Printf("\tUploading template to path:\t%s\n", templatePath)

			// Construct value path for vault
			valuePath := "values/" + subDir + "/" + name
			config.Log.Printf("\tUploading values to path:\t%s\n", valuePath)

			// Write templates to vault and output errors/warnings
			warn, err := mod.Write(templatePath, map[string]any{"data": fileBytes, "ext": ext}, config.Log)
			if err != nil || len(warn) > 0 {
				return warn, err
			}

			// Write values to vault and output any errors/warnings
			warn, err = mod.Write(valuePath, extractedValues, config.Log)
			if err != nil || len(warn) > 0 {
				return warn, err
			}
			if repairMappings {
				if dirSplit[0] == "Common" || strings.HasSuffix(file.Name(), ".mf.tmpl") {
					config.Log.Printf("Skipping inferred mapping repair for certificate/Common template %s\n", templateSubDir)
					continue
				}
				if len(dirSplit) < 2 {
					return nil, fmt.Errorf("mapping repair requires project/service directories: %s", templateSubDir)
				}
				mappingPath := strings.TrimSuffix(templatePath, "/template-file")
				existing, err := mod.ReadData(mappingPath)
				if err != nil {
					return nil, fmt.Errorf("read template mapping %s: %w", mappingPath, err)
				}
				if existing != nil {
					config.Log.Printf("Preserved existing template mapping %s\n", mappingPath)
					continue
				}
				mappings, err := inferTemplateMappings(string(fileBytes), dirSplit[1], valuePath, extractedValues)
				if err != nil {
					return nil, fmt.Errorf("infer template mappings for %s: %w", templateSubDir, err)
				}
				if len(mappings) == 0 {
					continue
				}
				// Modifier's existing API has no CAS. Repair requires exclusive
				// access to template mappings while the publish command runs.
				warn, err = mod.Write(mappingPath, mappings, config.Log)
				if err != nil {
					return warn, fmt.Errorf("write template mapping %s: %w", mappingPath, err)
				}
				if len(warn) > 0 {
					return warn, nil
				}
				config.Log.Printf("Restored template mapping %s\n", mappingPath)
			}
		} else {
			config.Log.Printf("\tSkippping template (templates must end in .tmpl):\t%s\n", file.Name())
		}
	}
	return nil, nil
}

func inferTemplateMappings(content, service, valuePath string, defaults map[string]any) (map[string]any, error) {
	t, err := template.New("template").Parse(content)
	if err != nil {
		return nil, err
	}
	mappings := make(map[string]any)
	for _, node := range t.Tree.Root.Nodes {
		if _, ok := node.(*parse.TextNode); ok {
			continue
		}
		action, ok := node.(*parse.ActionNode)
		if !ok {
			return nil, fmt.Errorf("mapping repair does not infer links within template control flow")
		}
		if len(action.Pipe.Decl) != 0 || len(action.Pipe.Cmds) != 1 {
			return nil, fmt.Errorf("mapping repair supports only bare fields and or defaults (line %d)", action.Line)
		}
		args := action.Pipe.Cmds[0].Args
		var field *parse.FieldNode
		bucket := "super-secrets/" + service
		switch len(args) {
		case 1:
			field, _ = args[0].(*parse.FieldNode)
		case 3:
			fn, ok := args[0].(*parse.IdentifierNode)
			if !ok || fn.Ident != "or" {
				return nil, fmt.Errorf("unsupported mapping action (line %d)", action.Line)
			}
			field, _ = args[1].(*parse.FieldNode)
			bucket = valuePath
		default:
			return nil, fmt.Errorf("unsupported mapping action (line %d)", action.Line)
		}
		if field == nil || len(field.Ident) != 1 || strings.Contains(field.Ident[0], "~") {
			return nil, fmt.Errorf("mapping repair requires a simple field name (line %d)", action.Line)
		}
		key := field.Ident[0]
		valueKey := key
		if bucket == valuePath {
			valueKey = strings.ReplaceAll(key, "_", ".")
			if _, ok := defaults[valueKey]; !ok {
				return nil, fmt.Errorf("mapping default was not published for field %s", key)
			}
		}
		if previous, ok := mappings[key].([]string); ok && (previous[0] != bucket || previous[1] != valueKey) {
			return nil, fmt.Errorf("conflicting mappings for field %s", key)
		}
		mappings[key] = []string{bucket, valueKey}
	}
	return mappings, nil
}
