package system

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"sync"
	"unsafe"

	"github.com/hashicorp/vault/api"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
	"github.com/trimble-oss/tierceron/pkg/vaulthelper/internal/lockedjson"
)

func (v *Vault) lockedAppRoleLogin(roleID, secretID string) (*string, error) {
	if v.client.OutputCurlString() {
		return nil, errors.New("cannot print a memonly AppRole login request")
	}
	for _, value := range []*string{&roleID, &secretID} {
		if err := protectMemory(nil, value); err != nil {
			return nil, err
		}
	}

	return v.lockedLogin("/v1/auth/approle/login", `{"role_id":`, `,"secret_id":`, roleID, secretID)
}

func (v *Vault) lockedJWTLogin(jwt, role string) (*string, error) {
	if v.client.OutputCurlString() {
		return nil, errors.New("cannot print a memonly JWT login request")
	}
	if err := protectMemory(nil, &jwt); err != nil {
		return nil, err
	}
	return v.lockedLogin("/v1/auth/jwt/login", `{"jwt":`, `,"role":`, jwt, role)
}

func (v *Vault) createLockedClientToken(token *api.TokenCreateRequest, role string) (string, error) {
	if v.client.OutputCurlString() {
		return "", errors.New("cannot print a memonly token creation request")
	}
	path := "/v1/auth/token/create"
	if role != "" {
		path += "/" + role
	}
	request := v.client.NewRequest("POST", path)
	if err := request.SetJSONBody(token); err != nil {
		return "", err
	}
	response, err := v.client.RawRequest(request)
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return "", err
	}
	if response == nil || response.Body == nil {
		return "", errors.New("missing token creation response body")
	}
	return readLockedCredential(response.Body, "auth", "client_token")
}

func (v *Vault) lockedLogin(path, prefix, middle, first, second string) (*string, error) {
	body, allocation, err := lockedLoginBody(prefix, middle, first, second)
	if err != nil {
		return nil, err
	}
	r := v.client.NewRequest("POST", path)
	// BodyBytes would cause Vault to regenerate the JSON body on redirects.
	reader := &lockedRequestReader{reader: bytes.NewReader(body)}
	r.Body = reader
	r.Headers.Set("Content-Type", "application/json")
	response, err := v.client.RawRequest(r)
	reader.mu.Lock()
	reader.reader = nil
	freeErr := memprotectopts.LockedFree(allocation)
	reader.mu.Unlock()
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err != nil || freeErr != nil {
		return nil, errors.Join(err, freeErr)
	}
	if response == nil || response.Body == nil {
		return nil, errors.New("missing Vault login response body")
	}
	return readLockedAppRoleToken(response.Body)
}

// The transport may still be reading when a server sends an early response.
// Invalidation waits for any in-flight read before the backing memory is freed.
type lockedRequestReader struct {
	mu     sync.Mutex
	reader *bytes.Reader
}

func (r *lockedRequestReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil {
		return 0, io.ErrClosedPipe
	}
	return r.reader.Read(p)
}

func (r *lockedRequestReader) Seek(offset int64, whence int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil {
		return 0, io.ErrClosedPipe
	}
	return r.reader.Seek(offset, whence)
}

func (r *lockedRequestReader) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil {
		return 0
	}
	return int(r.reader.Size())
}

func lockedLoginBody(prefix, middle, first, second string) (body, allocation []byte, err error) {
	const suffix = `}`
	overhead := len(prefix) + len(middle) + len(suffix) + 4
	maxCredentialBytes := (int(^uint(0)>>1) - overhead) / 6
	if len(first) > maxCredentialBytes || len(second) > maxCredentialBytes-len(first) {
		return nil, nil, errors.New("Vault login request is too large")
	}
	allocation, err = memprotectopts.LockedAlloc(overhead + 6*(len(first)+len(second)))
	if err != nil {
		return nil, nil, fmt.Errorf("allocate locked Vault login request: %w", err)
	}
	body, err = appendAppRoleQuote(append(allocation[:0], prefix...), first)
	if err == nil {
		body, err = appendAppRoleQuote(append(body, middle...), second)
	}
	if err != nil {
		return nil, nil, errors.Join(err, memprotectopts.LockedFree(allocation))
	}
	return append(body, suffix...), allocation, nil
}

func appendAppRoleQuote(dst []byte, value string) ([]byte, error) {
	// Pass a view rather than a string-to-byte conversion.
	b, err := jsontext.AppendQuote(dst, unsafe.Slice(unsafe.StringData(value), len(value)))
	if err != nil {
		return nil, errors.New("invalid UTF-8 in Vault login credentials")
	}
	return b, nil
}

func readLockedAppRoleToken(r io.Reader) (*string, error) {
	token, err := readLockedCredential(r, "auth", "client_token")
	if err != nil {
		return nil, fmt.Errorf("read Vault login token: %w", err)
	}
	return &token, nil
}

func readLockedCredential(r io.Reader, path ...string) (string, error) {
	decoded, err := lockedjson.ReadString(r, path...)
	if err != nil {
		return "", err
	}
	// The allocation lives until process-wide memory cleanup.
	token := unsafe.String(unsafe.SliceData(decoded), len(decoded))
	if err := protectMemory(nil, &token); err != nil {
		return "", errors.Join(err, memprotectopts.LockedFree(decoded))
	}
	return token, nil
}
