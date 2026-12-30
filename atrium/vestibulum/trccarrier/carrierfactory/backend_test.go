package carrierfactory

import (
	"context"
	"io"
	"log"
	"testing"

	"github.com/hashicorp/vault/sdk/framework"
	"github.com/hashicorp/vault/sdk/logical"
)

func TestTrcCreateQueuesStoredWickerRole(t *testing.T) {
	oldLogger, oldChan := logger, tokenEnvChan
	logger = log.New(io.Discard, "", 0)
	tokenEnvChan = make(chan map[string]any, 1)
	t.Cleanup(func() {
		logger, tokenEnvChan = oldLogger, oldChan
	})

	fields := map[string]any{
		"token":      "plugin-token",
		"vaddress":   "https://agent.example",
		"caddress":   "https://secret.example",
		"ctoken":     "certify-token",
		"configrole": "bamboo-role:bamboo-secret",
		"pubrole":    "pub-role:pub-secret",
		"wickerrole": "wicker-role:wicker-secret",
		"kubeconfig": "kube-config",
	}
	schema := make(map[string]*framework.FieldSchema, len(fields))
	for key := range fields {
		schema[key] = &framework.FieldSchema{Type: framework.TypeString}
	}
	req := &logical.Request{Path: "dev", Data: fields, Storage: &logical.InmemStorage{}}
	if _, err := TrcCreate(context.Background(), req, &framework.FieldData{Raw: fields, Schema: schema}); err != nil {
		t.Fatal(err)
	}

	select {
	case config := <-tokenEnvChan:
		wicker, ok := config["wickerroleptr"].(*string)
		if !ok || wicker == nil || *wicker != "wicker-role:wicker-secret" {
			t.Fatal("created curator configuration did not queue the wicker role")
		}
	default:
		t.Fatal("created curator configuration was not queued")
	}
}
