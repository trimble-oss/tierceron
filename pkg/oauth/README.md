# OAuth 2.0 / OIDC Package

A generic OAuth 2.0 and OpenID Connect (OIDC) implementation for Go that supports browser-based authentication flows with PKCE.

In `memonly` builds, token request forms and response bodies use locked
application buffers. Token fields are extracted before normal JSON decoding;
escaped fields require the updated tierceron-core extractor, and older
versions reject them rather than decode them into ordinary memory. Token
fields nested inside other response fields are rejected, and error responses
report the status without printing their bodies. Token allocations currently
remain locked until process-wide cleanup. This does not remove copies created
before these functions or inside HTTP/TLS.

## Features

- OAuth 2.0 Authorization Code Flow with PKCE
- OpenID Connect Discovery
- ID Token parsing and validation
- Browser-based login flow with local callback server
- Token refresh
- Generic implementation compatible with any OIDC provider (Trimble ID, Google, Azure AD, Okta, etc.)

## Usage Example

### Basic Login Flow

```go
package main

import (
    "context"
    "fmt"
    "log"
    
    "github.com/trimble-oss/tierceron/pkg/oauth"
)

func main() {
    ctx := context.Background()
    
    // Create OAuth client from discovery URL
    client, err := oauth.NewClientFromDiscovery(
        "https://identity.example.com/.well-known/openid-configuration",
        "your-client-id",
        "", // Empty for public client
        "http://localhost:8080/callback",
        []string{"openid", "profile", "email"},
    )
    if err != nil {
        log.Fatal(err)
    }
    
    // Perform browser-based login
    tokens, err := oauth.LoginWithBrowser(ctx, client, &oauth.LocalServerConfig{
        Port: 8080,
    })
    if err != nil {
        log.Fatal(err)
    }
    
    fmt.Printf("Access Token: %s\n", tokens.AccessToken)
    fmt.Printf("ID Token: %s\n", tokens.IDToken)
    
    // Parse ID token claims
    claims, err := oauth.ParseIDToken(tokens.IDToken)
    if err != nil {
        log.Fatal(err)
    }
    
    fmt.Printf("User: %s (%s)\n", claims.Name, claims.Email)
    fmt.Printf("Subject: %s\n", claims.Subject)
}
```

### Manual Flow (Without Browser Automation)

```go
// Generate PKCE challenge
pkce, err := oauth.GeneratePKCEChallenge()
if err != nil {
    log.Fatal(err)
}

// Generate state and nonce
state, _ := oauth.GenerateState()
nonce, _ := oauth.GenerateNonce()

// Get authorization URL
authURL := client.AuthorizationURL(state, nonce, pkce)
fmt.Printf("Visit: %s\n", authURL)

// After user completes auth and you receive the code...
tokens, err := client.ExchangeCode(ctx, code, pkce)
```

### Token Refresh

```go
// Refresh token when access token expires
newTokens, err := client.RefreshToken(ctx, tokens.RefreshToken)
if err != nil {
    log.Fatal(err)
}
```

### ID Token Verification

```go
// Verify ID token with full validation
claims, err := oauth.VerifyIDToken(
    ctx,
    tokens.IDToken,
    client.config.Discovery.JwksURI,
    client.config.ClientID,
    client.config.Discovery.Issuer,
    nonce,
)
```

## Integration with Trimble ID

```go
// Trimble ID specific example
client, err := oauth.NewClientFromDiscovery(
    "https://identity.example.com/.well-known/openid-configuration",
    "your-client-id",
    "",
    "http://localhost:8080/callback",
    []string{"openid", "profile", "email"},
)

// Use LoginWithBrowser for interactive terminal login
tokens, err := oauth.LoginWithBrowser(context.Background(), client, nil)
```

## Integration with trcsh

To integrate browser-based OAuth login into trcsh:

1. Add a new command handler (e.g., `login`)
2. Use `LoginWithBrowser` to authenticate
3. Store tokens securely (encrypted in config or vault)
4. Use access token for API calls
5. Refresh token when expired

### Example trcsh Integration

```go
// In trcsh command handler
func handleLogin(driverConfig *config.DriverConfig) error {
    client, err := oauth.NewClientFromDiscovery(
        os.Getenv("OAUTH_DISCOVERY_URL"),
        os.Getenv("OAUTH_CLIENT_ID"),
        "",
        "http://localhost:8080/callback",
        []string{"openid", "profile", "email"},
    )
    if err != nil {
        return err
    }
    
    tokens, err := oauth.LoginWithBrowser(context.Background(), client, nil)
    if err != nil {
        return err
    }
    
    // Store tokens in vault or encrypted config
    // ...
    
    return nil
}
```

## Security Considerations

- Always use PKCE for public clients
- Verify state parameter to prevent CSRF attacks
- Verify nonce in ID token to prevent replay attacks
- Use HTTPS for production redirect URIs
- Store tokens securely (encrypted)
- Implement proper token refresh logic
- For production JWT verification, consider using a full JWT library like `github.com/golang-jwt/jwt` or `github.com/lestrrat-go/jwx`

## Supported Providers

This implementation follows standard OAuth 2.0 and OIDC specifications and should work with any compliant provider:

- Trimble ID
- Google
- Microsoft Azure AD / Entra ID
- Okta
- Auth0
- Keycloak
- Any OIDC-compliant provider

## Dependencies

This package uses only Go standard library and has no external dependencies.
