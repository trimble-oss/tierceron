package deploy

import (
	"strings"
	"testing"
)

func TestRejectPluginService(t *testing.T) {
	for _, pluginName := range []string{"trcshk", "ninja", "trcsh"} {
		t.Run(pluginName, func(t *testing.T) {
			done := make(chan bool, 1)
			config := map[string]any{"trcsha256chan": done}
			err := rejectPluginService(pluginName, config, map[string]any{"trctype": "trcshpluginservice"})
			if err == nil || !strings.Contains(err.Error(), pluginName) {
				t.Fatalf("expected rejection for %s, got %v", pluginName, err)
			}
			if config["trcdeployerror"] != err {
				t.Fatal("deployment error not made available to caller")
			}
			select {
			case <-done:
			default:
				t.Fatal("deployment caller was not notified")
			}
		})
	}
}

func TestRejectPluginServiceAllowsOtherTypes(t *testing.T) {
	for _, pluginType := range []string{"agent", "vault", "trcflowpluginservice", ""} {
		t.Run(pluginType, func(t *testing.T) {
			done := make(chan bool, 1)
			config := map[string]any{"trcsha256chan": done}
			err := rejectPluginService("plugin", config, map[string]any{"trctype": pluginType})
			if err != nil {
				t.Fatalf("unexpected rejection: %v", err)
			}
			if _, ok := config["trcdeployerror"]; ok {
				t.Fatal("unexpected deployment error")
			}
			select {
			case <-done:
				t.Fatal("caller notified before deployment")
			default:
			}
		})
	}
}

func TestRejectPluginServiceWithoutCaller(t *testing.T) {
	err := rejectPluginService("trcshk", map[string]any{}, map[string]any{"trctype": "trcshpluginservice"})
	if err == nil {
		t.Fatal("expected rejection without an on-demand caller")
	}
}
