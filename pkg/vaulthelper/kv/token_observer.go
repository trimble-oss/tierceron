package kv

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
)

type TokenObservation struct {
	Address string
	Key     string
}

type tokenObserver struct {
	origin   string
	path     string
	key      string
	reloader *cache.TokenReloader
}

type tokenObservers struct {
	mu        sync.RWMutex
	observers []tokenObserver
}

var vaultTokenObservers tokenObservers

func RegisterTokenObservers(reloader *cache.TokenReloader, targets []TokenObservation) error {
	return vaultTokenObservers.register(reloader, targets)
}

func (o *tokenObservers) register(reloader *cache.TokenReloader, targets []TokenObservation) error {
	if reloader == nil || len(targets) == 0 {
		return errors.New("invalid Vault token observers")
	}
	observers := make([]tokenObserver, 0, len(targets))
	for _, target := range targets {
		address, err := url.Parse(target.Address)
		if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Host == "" ||
			address.User != nil || address.RawQuery != "" || address.Fragment != "" || target.Key == "" {
			return errors.New("invalid Vault token observer address or key")
		}
		observers = append(observers, tokenObserver{
			origin: strings.ToLower(address.Scheme + "://" + address.Host),
			path:   strings.TrimRight(address.EscapedPath(), "/"),
			key:    target.Key, reloader: reloader,
		})
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.observers = append(o.observers, observers...)
	return nil
}

func (o *tokenObservers) observe(req *http.Request, status int) {
	if status != http.StatusForbidden {
		return
	}
	token := req.Header.Get("X-Vault-Token")
	if token == "" {
		return
	}
	origin := strings.ToLower(req.URL.Scheme + "://" + req.URL.Host)
	path := req.URL.EscapedPath()
	o.mu.RLock()
	defer o.mu.RUnlock()
	for _, observer := range o.observers {
		if observer.origin == origin && (observer.path == "" || path == observer.path || strings.HasPrefix(path, observer.path+"/")) {
			observer.reloader.NotifyResponse(observer.key, &token, status, time.Now())
		}
	}
}

type tokenObservingTransport struct {
	base      http.RoundTripper
	observers *tokenObservers
}

func (t *tokenObservingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(req)
	if err == nil && response != nil {
		t.observers.observe(req, response.StatusCode)
	}
	return response, err
}

func (t *tokenObservingTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
