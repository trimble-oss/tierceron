package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/memonly"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
)

var protectMemory = memprotectopts.MemProtect

// Config holds the OAuth/OIDC client configuration
type Config struct {
	ClientID     string
	ClientSecret string // Optional for public clients
	RedirectURL  string
	Scopes       []string
	Discovery    *OIDCDiscovery
}

// TokenResponse represents the OAuth token response
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// Client represents an OAuth/OIDC client
type Client struct {
	config *Config
}

// NewClient creates a new OAuth client with the given configuration
func NewClient(config *Config) *Client {
	return &Client{config: config}
}

// NewClientFromDiscovery creates a new OAuth client by fetching the discovery document
func NewClientFromDiscovery(discoveryURL, clientID, clientSecret, redirectURL string, scopes []string) (*Client, error) {
	discovery, err := GetDiscovery(discoveryURL)
	if err != nil {
		return nil, err
	}

	return &Client{
		config: &Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Scopes:       scopes,
			Discovery:    discovery,
		},
	}, nil
}

// AuthorizationURL builds the authorization URL for the OAuth flow
func (c *Client) AuthorizationURL(state, nonce string, pkce *PKCEChallenge) string {
	return c.AuthorizationURLWithPrompt(state, nonce, pkce, false)
}

// AuthorizationURLWithPrompt builds the authorization URL with optional login prompt
// Set forceLoginPrompt to true to force a new login even if a session exists
func (c *Client) AuthorizationURLWithPrompt(state, nonce string, pkce *PKCEChallenge, forceLoginPrompt bool) string {
	params := url.Values{}
	params.Set("client_id", c.config.ClientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", c.config.RedirectURL)
	params.Set("scope", strings.Join(c.config.Scopes, " "))
	params.Set("state", state)

	if forceLoginPrompt {
		params.Set("prompt", "login")
	}

	if nonce != "" {
		params.Set("nonce", nonce)
	}

	if pkce != nil {
		params.Set("code_challenge", pkce.Challenge)
		params.Set("code_challenge_method", pkce.Method)
	}

	return c.config.Discovery.AuthorizationEndpoint + "?" + params.Encode()
}

// ExchangeCode exchanges an authorization code for tokens
func (c *Client) ExchangeCode(ctx context.Context, code string, pkce *PKCEChallenge) (*TokenResponse, error) {
	if memonly.IsMemonly() {
		if err := protectMemory(nil, &code); err != nil {
			return nil, err
		}
		if pkce != nil {
			if err := protectMemory(nil, &pkce.Verifier); err != nil {
				return nil, err
			}
		}
	}
	data := url.Values{}
	data.Set("grant_type", "authorization_code")
	data.Set("code", code)
	data.Set("redirect_uri", c.config.RedirectURL)
	data.Set("client_id", c.config.ClientID)

	if c.config.ClientSecret != "" {
		data.Set("client_secret", c.config.ClientSecret)
	}

	if pkce != nil {
		data.Set("code_verifier", pkce.Verifier)
	}

	return c.requestToken(ctx, data)
}

// RefreshToken exchanges a refresh token for new tokens
func (c *Client) RefreshToken(ctx context.Context, refreshToken string) (*TokenResponse, error) {
	if memonly.IsMemonly() {
		if err := protectMemory(nil, &refreshToken); err != nil {
			return nil, err
		}
	}
	data := url.Values{}
	data.Set("grant_type", "refresh_token")
	data.Set("refresh_token", refreshToken)
	data.Set("client_id", c.config.ClientID)

	if c.config.ClientSecret != "" {
		data.Set("client_secret", c.config.ClientSecret)
	}

	return c.requestToken(ctx, data)
}

// requestToken sends a token request to the token endpoint
func (c *Client) requestToken(ctx context.Context, data url.Values) (result *TokenResponse, resultErr error) {
	var requestBody io.Reader
	var form *lockedForm
	if memonly.IsMemonly() {
		if err := protectMemory(nil, &c.config.ClientSecret); err != nil {
			return nil, err
		}
		if c.config.ClientSecret != "" {
			data.Set("client_secret", c.config.ClientSecret)
		}
		var err error
		form, err = newLockedForm(data)
		if err != nil {
			return nil, fmt.Errorf("allocate locked OAuth request: %w", err)
		}
		defer func() {
			if err := form.release(); err != nil {
				result = nil
				resultErr = errors.Join(resultErr, fmt.Errorf("release locked OAuth request: %w", err))
			}
		}()
		requestBody, err = form.reader()
		if err != nil {
			return nil, err
		}
	} else {
		requestBody = strings.NewReader(data.Encode())
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.config.Discovery.TokenEndpoint, requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create token request: %w", err)
	}
	if form != nil {
		req.ContentLength = int64(len(form.data))
		req.GetBody = form.reader
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange token: %w", err)
	}
	defer resp.Body.Close()

	var body []byte
	if memonly.IsMemonly() {
		body, err = memprotectopts.LockedReadAll(resp.Body)
		if err == nil {
			defer func() {
				if err := memprotectopts.LockedFree(body); err != nil {
					result = nil
					resultErr = errors.Join(resultErr, fmt.Errorf("release locked token response: %w", err))
				}
			}()
		}
	} else {
		body, err = io.ReadAll(resp.Body)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read token response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		if memonly.IsMemonly() {
			return nil, fmt.Errorf("token endpoint returned status %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("token endpoint returned status %d: %s", resp.StatusCode, string(body))
	}

	var lockedTokens map[string]string
	if memonly.IsMemonly() {
		if err := rejectNestedTokenFields(body); err != nil {
			return nil, err
		}
		lockedTokens, err = memprotectopts.ExtractLockedStrings(body, "access_token", "refresh_token", "id_token")
		if err != nil {
			return nil, fmt.Errorf("extract locked token response: %w", err)
		}
		if err := validateRedactedTokens(body, lockedTokens); err != nil {
			return nil, err
		}
	}
	var tokenResp TokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return nil, fmt.Errorf("failed to parse token response: %w", err)
	}
	if memonly.IsMemonly() {
		for key, destination := range map[string]*string{
			"access_token": &tokenResp.AccessToken, "refresh_token": &tokenResp.RefreshToken, "id_token": &tokenResp.IDToken,
		} {
			if token, ok := lockedTokens[key]; ok {
				*destination = token
			}
		}
		for _, value := range []*string{&tokenResp.AccessToken, &tokenResp.RefreshToken, &tokenResp.IDToken} {
			if err := protectMemory(nil, value); err != nil {
				return nil, err
			}
		}
	}

	return &tokenResp, nil
}

func rejectNestedTokenFields(body []byte) error {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(body))
	if decoder.PeekKind() != '{' {
		return errors.New("invalid OAuth token response")
	}
	if err := scanOAuthValue(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.ReadValue(); err != io.EOF {
		return errors.New("unexpected data after OAuth token response")
	}
	return nil
}

func scanOAuthValue(decoder *jsontext.Decoder, depth int) error {
	switch decoder.PeekKind() {
	case '{':
		if _, err := decoder.ReadToken(); err != nil {
			return errors.New("invalid OAuth token response object")
		}
		for decoder.PeekKind() == '"' {
			key, err := decoder.ReadToken()
			if err != nil {
				return errors.New("invalid OAuth token response field")
			}
			name := key.String()
			if depth > 0 && (name == "access_token" || name == "refresh_token" || name == "id_token") &&
				decoder.PeekKind() == '"' {
				return errors.New("OAuth token response contains a nested token field")
			}
			if err := scanOAuthValue(decoder, depth+1); err != nil {
				return err
			}
		}
		if _, err := decoder.ReadToken(); err != nil {
			return errors.New("invalid OAuth token response object")
		}
	case '[':
		if _, err := decoder.ReadToken(); err != nil {
			return errors.New("invalid OAuth token response array")
		}
		for decoder.PeekKind() != ']' {
			if err := scanOAuthValue(decoder, depth+1); err != nil {
				return err
			}
		}
		if _, err := decoder.ReadToken(); err != nil {
			return errors.New("invalid OAuth token response array")
		}
	default:
		if _, err := decoder.ReadValue(); err != nil {
			return errors.New("invalid OAuth token response value")
		}
	}
	return nil
}

// Fail closed if an older core extractor leaves escaped or duplicate tokens in
// the response before the ordinary decoder sees it.
func validateRedactedTokens(body []byte, tokens map[string]string) error {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(body))
	if decoder.PeekKind() != '{' {
		return errors.New("invalid OAuth token response")
	}
	if _, err := decoder.ReadToken(); err != nil {
		return errors.New("invalid OAuth token response")
	}
	for decoder.PeekKind() == '"' {
		key, err := decoder.ReadToken()
		if err != nil {
			return errors.New("invalid OAuth token response field")
		}
		name := key.String()
		value, err := decoder.ReadValue()
		if err != nil {
			return errors.New("invalid OAuth token response value")
		}
		if name != "access_token" && name != "refresh_token" && name != "id_token" {
			continue
		}
		if value.Kind() == '"' && len(value) > 2 {
			if _, ok := tokens[name]; !ok {
				return errors.New("OAuth token was not extracted into locked memory")
			}
			for _, b := range value[1 : len(value)-1] {
				if b != 'X' {
					return errors.New("OAuth token was not redacted before decoding")
				}
			}
		}
	}
	if _, err := decoder.ReadToken(); err != nil {
		return errors.New("invalid OAuth token response")
	}
	if _, err := decoder.ReadValue(); err != io.EOF {
		return errors.New("unexpected data after OAuth token response")
	}
	return nil
}

// LogoutURL builds the logout URL for ending the session
func (c *Client) LogoutURL(idTokenHint, postLogoutRedirectURI string) string {
	if c.config.Discovery.EndSessionEndpoint == "" {
		return ""
	}

	params := url.Values{}
	if idTokenHint != "" {
		params.Set("id_token_hint", idTokenHint)
	}
	if postLogoutRedirectURI != "" {
		params.Set("post_logout_redirect_uri", postLogoutRedirectURI)
	}

	return c.config.Discovery.EndSessionEndpoint + "?" + params.Encode()
}
