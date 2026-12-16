//go:build azrcr

package repository

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/containers/azcontainerregistry"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/trimble-oss/tierceron/pkg/utils/config"
)

// getRegistryName returns the container registry name from the config map.
// It first checks for "trcaltplugin" and falls back to "trcplugin" if not found.
func getRegistryName(pluginToolConfig *map[string]any) string {
	if trcRegistryName, ok := (*pluginToolConfig)["trcaltplugin"].(string); ok && len(trcRegistryName) > 0 {
		return trcRegistryName
	}
	if trcPlugin, ok := (*pluginToolConfig)["trcplugin"].(string); ok {
		return trcPlugin
	}
	return ""
}

func getImageSHA(driverConfig *config.DriverConfig, svc *azidentity.ClientSecretCredential, pluginToolConfig map[string]any) error {
	err := ValidateRepository(driverConfig, pluginToolConfig)
	if err != nil {
		return err
	}

	registryName := getRegistryName(&pluginToolConfig)

	client, err := azcontainerregistry.NewClient(
		pluginToolConfig["acrrepository"].(string),
		svc, nil)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("failed to create client: %v", err)
		return err
	}
	ctx := context.Background()
	latestTag := ""
	pager := client.NewListTagsPager(registryName, &azcontainerregistry.ClientListTagsOptions{
		MaxNum:  to.Ptr[int32](1),
		OrderBy: to.Ptr(azcontainerregistry.ArtifactTagOrderByLastUpdatedOnDescending),
	})
foundTag:
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			driverConfig.CoreConfig.Log.Printf("Failed to advance page for tags: %v", err)
			return err
		}
		for _, v := range page.Tags {
			latestTag = *v.Name // Always only returns 1 tag due to MaxNum being set
			if latestTag != "" {
				break foundTag
			}
		}
	}

	// Get manifest
	manifestRes, err := client.GetManifest(ctx, registryName, latestTag, &azcontainerregistry.ClientGetManifestOptions{Accept: to.Ptr(string(azcontainerregistry.ContentTypeApplicationVndDockerDistributionManifestV2JSON))})
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("failed to get manifest: %v", err)
		return err
	}

	reader, err := azcontainerregistry.NewDigestValidationReader(*manifestRes.DockerContentDigest, manifestRes.ManifestData)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("failed to create validation reader: %v", err)
		return err
	}
	manifest, err := io.ReadAll(reader)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("failed to read manifest data: %v", err)
		return err
	}

	// Get config
	var manifestJSON map[string]any
	err = json.Unmarshal(manifest, &manifestJSON)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("failed to unmarshal manifest: %v", err)
		return err
	}
	// Get layers
	layers := manifestJSON["layers"].([]any)
	blobClient, err := azcontainerregistry.NewBlobClient(pluginToolConfig["acrrepository"].(string), svc, nil)
	if err != nil {
		return errors.New("Failed to create blob client:" + err.Error())
	}

	for i := len(layers) - 1; i >= 0; i-- {
		if layer, layerOk := layers[i].(map[string]any)["digest"]; layerOk {
			if layerD, ok := layer.(string); ok {
				sha256, shaErr := GetImageShaFromLayer(blobClient, registryName, layerD, pluginToolConfig, driverConfig.CoreConfig.Log)
				if shaErr != nil {
					return errors.New("Failed to load image sha from layer:" + shaErr.Error())
				}
				if _, ok := pluginToolConfig["trcsha256"]; !ok {
					// Not looking for anything in particular so just grab the last image.
					break
				} else {
					if pluginToolConfig["trcsha256"].(string) == sha256 {
						pluginToolConfig["imagesha256"] = sha256
						break
					}
				}
			}
		}
	}

	if pluginToolConfig["imagesha256"] == nil || pluginToolConfig["trcsha256"] == nil || pluginToolConfig["imagesha256"].(string) != pluginToolConfig["trcsha256"].(string) {
		if pluginToolConfig["codebundledeployPtr"] != nil && pluginToolConfig["codebundledeployPtr"].(bool) {
			errMessage := fmt.Sprintf("image not certified.  cannot deploy image for %s", pluginToolConfig["trcplugin"])
			return errors.New(errMessage)
		}
	}
	return nil
}

func GetImageShaFromLayer(blobClient *azcontainerregistry.BlobClient, name string, digest string, pluginToolConfig map[string]any, logger *log.Logger) (string, error) {
	maxRetries := 3
	retryDelay := 2 * time.Second

	var configRes azcontainerregistry.BlobClientGetBlobResponse
	var err error

	// Retry GetBlob operation on timeout
	for attempt := 1; attempt <= maxRetries; attempt++ {
		configRes, err = blobClient.GetBlob(context.Background(), name, digest, nil)
		if err == nil {
			break
		}

		// Check if error is timeout related
		if isTimeoutError(err) {
			if attempt < maxRetries {
				logger.Printf("GetBlob attempt %d/%d failed with timeout, retrying in %v: %v\n", attempt, maxRetries, retryDelay, err)
				time.Sleep(retryDelay)
				retryDelay *= 2 // Exponential backoff
				continue
			}
		}
		return "", errors.New("Failed to get config:" + err.Error())
	}
	writingFile := false
	sha := ""
writeToFile:
	reader, readErr := azcontainerregistry.NewDigestValidationReader(digest, configRes.BlobData)
	if readErr != nil {
		return "", errors.New("Failed to create validation reader" + readErr.Error())
	}

	var layerData []byte
	var configErr error

	// Retry ReadAll operation on timeout
	for attempt := 1; attempt <= maxRetries; attempt++ {
		layerData, configErr = io.ReadAll(reader)
		if configErr == nil {
			break
		}

		// Check if error is timeout related
		if isTimeoutError(configErr) {
			if attempt < maxRetries {
				logger.Printf("ReadAll attempt %d/%d failed with timeout, retrying in %v: %v\n", attempt, maxRetries, retryDelay, configErr)
				time.Sleep(retryDelay)
				retryDelay *= 2 // Exponential backoff

				// Need to re-fetch the blob to get a fresh reader
				configRes, err = blobClient.GetBlob(context.Background(), name, digest, nil)
				if err != nil {
					return "", errors.New("Failed to get config on retry:" + err.Error())
				}
				reader, readErr = azcontainerregistry.NewDigestValidationReader(digest, configRes.BlobData)
				if readErr != nil {
					return "", errors.New("Failed to create validation reader on retry:" + readErr.Error())
				}
				continue
			}
		}
		return "", errors.New("Failed to read config data:" + configErr.Error())
	}

	pluginTarredData, gUnZipError := gUnZipData(&layerData)
	if gUnZipError != nil {
		return "", errors.New("gunzip failed")
	}

	tarReader := tar.NewReader(gzipReader)
	if writingFile {
		writingFile = false
		err := deployImage(tarReader, pluginToolConfig)
		if err != nil {
			fmt.Println("Unable to deploy image.")
			return sha, err
		} else {
			return sha, nil
		}
	} else {
		hash := sha256.New()
		for {
			_, err := tarReader.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", err
			}
			if _, err := io.Copy(hash, tarReader); err != nil {
				return "", err
			}
		}
		sha = hex.EncodeToString(hash.Sum(nil))
	}

	if pluginToolConfig["trcsha256"] != nil && pluginToolConfig["trcsha256"].(string) == sha {
		if pluginToolConfig["codebundledeployPtr"] != nil && pluginToolConfig["codebundledeployPtr"].(bool) {
			writingFile = true
			goto writeToFile
		}
	}

	return sha, nil
}

// Return url to the image to be used for download.
func GetImageAndShaFromDownload(driverConfig *config.DriverConfig, pluginToolConfig map[string]any) error {
	for _, key := range []string{"azureTenantId", "azureClientId", "azureClientSecret", "acrrepository", "trcplugin"} {
		if _, ok := pluginToolConfig[key].(string); !ok {
			return errors.New(fmt.Sprintf("missing required Plugintool and plugin configurations %s", key))
		}
	}
	svc, err := azidentity.NewClientSecretCredential(
		pluginToolConfig["azureTenantId"].(string),
		pluginToolConfig["azureClientId"].(string),
		pluginToolConfig["azureClientSecret"].(string),
		nil)
	if err != nil {
		return err
	}

	imageErr := getImageSHA(driverConfig, svc, pluginToolConfig)
	if imageErr != nil {
		return imageErr
	}

	return nil
}

// Pushes image to docker registry from: "rawImageFile", and "pluginname" in the map pluginToolConfig.
func PushImage(driverConfig *config.DriverConfig, pluginToolConfig map[string]any) error {
	err := ValidateRepository(driverConfig, pluginToolConfig)
	if err != nil {
		return err
	}

	// Check for required ACR credentials
	for _, key := range []string{"azureTenantId", "azureClientId", "azureClientSecret"} {
		if val, ok := pluginToolConfig[key]; !ok || len(val.(string)) == 0 {
			driverConfig.CoreConfig.Log.Printf("ACR credential %v undefined. Refusing to continue.\n", key)
			return fmt.Errorf("undefined ACR credential: %v", key)
		}
	}

	dockerCli, err := client.New(client.FromEnv)
	if err != nil {
		return errors.New("failed to create Docker client: " + err.Error())
	}

	repo := strings.TrimPrefix(pluginToolConfig["acrrepository"].(string), "https://")
	sourceName := pluginToolConfig["pluginNamePtr"].(string)
	aliases := strings.Split(pluginToolConfig["pushAliasPtr"].(string), ",")

	if len(pluginToolConfig["pushAliasPtr"].(string)) == 0 {
		// If we did not specify any aliases, default to the plugin's name
		aliases = []string{pluginToolConfig["pluginNamePtr"].(string)}
	}

	// If we're building our image, it doesn't necessarily exist on remote
	// and either way, we don't need to pull it.
	if len(pluginToolConfig["buildImagePtr"].(string)) == 0 {
		summary, err := dockerCli.ImageList(context.Background(), client.ImageListOptions{
			Filters: make(client.Filters).Add("reference", sourceName),
		})
		if err != nil {
			return errors.New("Failed to list existing images: " + err.Error())
		}

		if len(summary.Items) == 0 {
			driverConfig.CoreConfig.Log.Printf("Pulling %v from remote\n", sourceName)
			sourceName = repo + "/" + sourceName
			err = pullQualifiedName(dockerCli, driverConfig, pluginToolConfig, sourceName)
			if err != nil {
				driverConfig.CoreConfig.Log.Printf("Failed to pull image %v from remote, is this image built and pushed?", sourceName)
				return err
			}
		} else {
			driverConfig.CoreConfig.Log.Printf("Discovered already existing %v image, will remove it upon successful push.", sourceName)
		}
	}

	for _, alias := range aliases {
		qualifiedAlias := repo + "/" + alias // Prepend repo URL to all aliases
		_, err = dockerCli.ImageTag(context.Background(), client.ImageTagOptions{Source: sourceName, Target: qualifiedAlias})
		if err != nil {
			driverConfig.CoreConfig.Log.Printf("Failed to tag image to %v: %v\n", qualifiedAlias, err)
			return err
		}

		pushQualifiedName(dockerCli, driverConfig, pluginToolConfig, qualifiedAlias)
		deleteDockerImage(qualifiedAlias) // Remove registry-tagged image
	}

	deleteDockerImage(sourceName) // Remove locally-tagged image
	return nil
}

func pullQualifiedName(dockerCli *client.Client, driverConfig *config.DriverConfig, pluginToolConfig map[string]any, qualifiedName string) error {
	authConfig := registry.AuthConfig{
		Username: pluginToolConfig["azureClientId"].(string),
		Password: pluginToolConfig["azureClientSecret"].(string),
	}
	encodedJSON, err := json.Marshal(authConfig)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("Failed to encode Docker auth configuration: %v\n", err)
		return err
	}
	authStr := base64.URLEncoding.EncodeToString(encodedJSON)
	pullResponse, err := dockerCli.ImagePull(context.Background(), qualifiedName, client.ImagePullOptions{
		RegistryAuth: authStr,
	})
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("Failed to pull image from ACR: %v\n", err)
		return err
	}

	defer pullResponse.Close()
	_, err = io.Copy(os.Stdout, pullResponse)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("Failed to read pull response: %v\n", err)
		return err
	}

	driverConfig.CoreConfig.Log.Printf("Pulled %v from ACR successfully.\n", qualifiedName)
	return nil
}

func pushQualifiedName(dockerCli *client.Client, driverConfig *config.DriverConfig, pluginToolConfig map[string]any, qualifiedName string) error {
	authConfig := registry.AuthConfig{
		Username: pluginToolConfig["azureClientId"].(string),
		Password: pluginToolConfig["azureClientSecret"].(string),
	}
	encodedJSON, err := json.Marshal(authConfig)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("Failed to encode Docker auth configuration: %v\n", err)
		return err
	}
	authStr := base64.URLEncoding.EncodeToString(encodedJSON)

	pushResponse, err := dockerCli.ImagePush(context.Background(), qualifiedName, client.ImagePushOptions{
		RegistryAuth: authStr,
	})
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("Failed to push image to ACR: %v\n", err)
		return err
	}
	defer pushResponse.Close()

	_, err = io.Copy(os.Stdout, pushResponse)
	if err != nil {
		driverConfig.CoreConfig.Log.Printf("Failed to read push response: %v\n", err)
		return err
	}

	driverConfig.CoreConfig.Log.Printf("Image %s pushed to ACR successfully.\n", qualifiedName)
	return nil
}

func deleteDockerImage(imageName string) error {
	ctx := context.Background()
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return err
	}

	_, err = cli.ImageRemove(ctx, imageName, client.ImageRemoveOptions{
		Force:         true,
		PruneChildren: true,
	})
	return err
}

func ValidateRepository(driverConfig *config.DriverConfig, pluginToolConfig map[string]any) error {
	if val, ok := pluginToolConfig["acrrepository"]; !ok || len(val.(string)) == 0 {
		driverConfig.CoreConfig.Log.Printf("Acr repository undefined.  Refusing to continue.\n")
		return errors.New("undefined acr repository")
	}

	if !strings.HasPrefix(pluginToolConfig["acrrepository"].(string), "https://") {
		driverConfig.CoreConfig.Log.Printf("Malformed Acr repository.  https:// required.  Refusing to continue.\n")
		return errors.New("malformed acr repository - https:// required")
	}

	return nil
}

// isTimeoutError checks if the error is a timeout or connection-related error
func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}

	// Check for common timeout and connection error patterns
	errStr := err.Error()
	if strings.Contains(errStr, "timeout") ||
		strings.Contains(errStr, "Timeout") ||
		strings.Contains(errStr, "timed out") ||
		strings.Contains(errStr, "connection reset") ||
		strings.Contains(errStr, "connection refused") ||
		strings.Contains(errStr, "EOF") {
		return true
	}

	// Check for net.Error timeout
	if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		return true
	}

	return false
}
