package servercapauth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	"github.com/trimble-oss/tierceron-hat/cap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRoleTokenDeliveryRequiresAuthorizationAndRefreshesExpired(t *testing.T) {
	tokens := cache.NewTokenCacheEmpty()
	old, cert, newToken, newCert := "old", "cert", "new", "new-cert"
	if err := tokens.AddTokens(map[string]cache.TokenInfo{
		"token":  {Token: &old, ExpiresAt: time.Now().Add(-time.Minute), ExpirationKnown: true},
		"ctoken": {Token: &cert, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
	}); err != nil {
		t.Fatal(err)
	}

	refreshed := make(chan struct{}, 1)
	reloader, err := cache.NewTokenReloader(tokens, []string{"token", "ctoken"}, 10*time.Millisecond,
		func(context.Context) (map[string]cache.TokenInfo, error) {
			select {
			case refreshed <- struct{}{}:
			default:
			}
			return map[string]cache.TokenInfo{
				"token":  {Token: &newToken, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
				"ctoken": {Token: &newCert, ExpiresAt: time.Now().Add(time.Hour), ExpirationKnown: true},
			}, nil
		}, func(err error) { t.Errorf("refresh failed: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { defer close(finished); reloader.Run(ctx) }()
	defer func() { cancel(); <-finished }()
	remembered := map[string]string{"token": old, "ctoken": cert}
	intercept := roleTokenInterceptorWithMemorize(tokens, reloader, func(token, cert *string) {
		remembered["token"] = *token
		remembered["ctoken"] = *cert
	})
	request := func(key, authorized string) (*cap.PenseReply, error) {
		t.Helper()
		result, err := intercept(ctx, &cap.PenseRequest{PenseIndex: key}, &grpc.UnaryServerInfo{FullMethod: "/cap.Cap/Pense"},
			func(context.Context, any) (any, error) {
				if authorized == "authorized" {
					authorized = remembered[key]
				}
				return &cap.PenseReply{Pense: authorized}, nil
			})
		if err != nil {
			return nil, err
		}
		reply, ok := result.(*cap.PenseReply)
		if !ok {
			return nil, errors.New("unexpected reply type")
		}
		return reply, nil
	}
	for _, denied := range []string{"....", "Pense undefined"} {
		reply, err := request("token", denied)
		if err != nil || reply.Pense != denied {
			t.Fatal("unauthorized token request was changed")
		}
	}
	select {
	case <-refreshed:
		t.Fatal("unauthorized request triggered refresh")
	default:
	}
	reply, err := request("ctoken", "authorized")
	if err != nil || reply.Pense != cert {
		t.Fatal("valid authorized token was not returned")
	}
	if _, err := request("token", "authorized"); status.Code(err) != codes.Unavailable {
		t.Fatalf("expired token was delivered: %v", err)
	}
	select {
	case <-refreshed:
	case <-time.After(time.Second):
		t.Fatal("expired token did not trigger refresh")
	}
	deadline := time.After(time.Second)
	for tokens.GetToken("token") != &newToken {
		select {
		case <-deadline:
			t.Fatal("replacement tokens were not cached")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	reply, err = request("token", "authorized")
	if err != nil || reply.Pense != newToken {
		t.Fatal("refreshed token was not returned")
	}
	if remembered["token"] != newToken || remembered["ctoken"] != newCert {
		t.Fatal("refreshed token pair was not re-memorized")
	}
}

func TestRememorizationSerializesTokenDelivery(t *testing.T) {
	tokens := cache.NewTokenCacheEmpty()
	oldToken, oldCert, newToken, newCert := "old-token", "old-cert", "new-token", "new-cert"
	old := map[string]cache.TokenInfo{"token": {Token: &oldToken}, "ctoken": {Token: &oldCert}}
	updated := map[string]cache.TokenInfo{"token": {Token: &newToken}, "ctoken": {Token: &newCert}}
	if err := tokens.AddTokens(old); err != nil {
		t.Fatal(err)
	}
	rememberedToken, rememberedCert := "", ""
	intercept := roleTokenInterceptorWithMemorize(tokens, nil, func(token, cert *string) {
		rememberedToken, rememberedCert = *token, *cert
	})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_, err := intercept(context.Background(), &cap.PenseRequest{PenseIndex: "token"},
					&grpc.UnaryServerInfo{FullMethod: "/cap.Cap/Pense"}, func(context.Context, any) (any, error) {
						if !((rememberedToken == oldToken && rememberedCert == oldCert) ||
							(rememberedToken == newToken && rememberedCert == newCert)) {
							return nil, errors.New("mixed remembered token pair")
						}
						return &cap.PenseReply{Pense: rememberedToken}, nil
					})
				if err != nil {
					t.Errorf("token delivery: %v", err)
					return
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		if err := tokens.AddTokens(updated); err != nil {
			t.Fatal(err)
		}
		if err := tokens.AddTokens(old); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}
