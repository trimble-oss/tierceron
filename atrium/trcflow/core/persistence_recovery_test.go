package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	mysql "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/memory"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/glycerine/bchan"
	bitcore "github.com/trimble-oss/tierceron-core/v2/bitlock"
	coreoptsbase "github.com/trimble-oss/tierceron-core/v2/buildopts/coreopts"
	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig/cache"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	trcdb "github.com/trimble-oss/tierceron/atrium/trcdb"
	trcengine "github.com/trimble-oss/tierceron/atrium/trcdb/engine"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
	"github.com/trimble-oss/tierceron/pkg/trcx/extract"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	"github.com/trimble-oss/tierceron/pkg/vaulthelper/system"
)

func TestUpdatePersistsAfterAnotherFlowQueueError(t *testing.T) {
	db := memory.NewDatabase("testdb")
	logger := log.New(io.Discard, "", 0)
	machine := &TrcFlowMachineContext{
		DriverConfig: &config.DriverConfig{CoreConfig: &coreconfig.CoreConfig{Log: logger, Env: "dev", EnvBasis: "dev"}},
		TierceronEngine: &trcengine.TierceronEngine{Database: db, Context: sql.NewEmptyContext().WithCurrentDB("testdb"),
			Engine: mysql.NewDefault(sql.NewDatabaseProvider(db))},
	}
	broken := &TrcFlowContext{FlowHeader: &flowcore.FlowHeaderType{Name: "Broken", SourceAlias: "testdb"}, QueryLock: &sync.Mutex{}, ChangeFlowName: "MissingQueue"}
	for _, keys := range [][]string{{"first", "second"}, {"first", "second", "third"}} {
		if err := machine.vaultPersistPushRemoteChanges(broken, keys, keys, false, nil, nil); err == nil {
			t.Fatal("expected a SQL error reading the missing change table")
		}
		if !changesLock.TryLock() {
			changesLock.Unlock() // Do not wedge the rest of the suite on regression.
			t.Fatalf("a %d-key flow's SQL error blocked all subsequent drains", len(keys))
		}
		changesLock.Unlock()
	}

	old, base := coreopts.BuildOptions, coreoptsbase.BuildOptions
	t.Cleanup(func() { coreopts.BuildOptions, coreoptsbase.BuildOptions = old, base })
	coreopts.NewOptionsBuilder(coreopts.LoadOptions())
	t.Setenv("VAULT_TOKEN", "")
	writes := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sys/health" {
			fmt.Fprint(w, `{"initialized":true,"sealed":false}`)
			return
		}
		if r.Method != http.MethodPut || r.URL.Path != "/v1/super-secrets/data/dev/Index/Example/id/42/Widgets" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var record struct{ Data map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&record); err != nil {
			t.Error(err)
		}
		writes <- record.Data["label"]
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	token := "fixture-token"
	var err error
	machine.DriverConfig.CoreConfig.TokenCache, err = cache.NewTokenCache("config_token_dev_unrestricted", &token, &server.URL)
	if err != nil {
		t.Fatal(err)
	}
	machine.Vault, err = system.NewVault(false, &server.URL, "dev", false, false, false, logger)
	if err != nil {
		t.Fatal(err)
	}
	channel := bchan.New(1)
	machine.ChannelMap = map[flowcore.FlowNameType]*bchan.Bchan{"Widgets": channel}
	flow := &TrcFlowContext{FlowHeader: &flowcore.FlowHeaderType{Name: "Widgets", SourceAlias: "testdb", Source: "Example"},
		QueryLock: &sync.Mutex{}, Logger: logger, Vault: machine.Vault, ChangeFlowName: "Widgets_Changes",
		FlowData: &extract.TemplateResultData{InterfaceTemplateSection: map[string]any{"templates": map[string]any{}},
			SecretSection: map[string]map[string]map[string]string{"super-secrets": {"Widgets": {"label": ""}}}},
	}
	run := func(query string) {
		t.Helper()
		if _, _, _, err := trcdb.Query(machine.TierceronEngine, query, flow.QueryLock); err != nil {
			t.Fatal(err)
		}
	}
	run("CREATE TABLE testdb.Widgets (id BIGINT PRIMARY KEY, label TEXT)")
	run("CREATE TABLE testdb.Widgets_Changes (id BIGINT PRIMARY KEY, changeType TEXT, updateTime TIMESTAMP)")
	run("INSERT INTO testdb.Widgets VALUES (42,'original')")
	machine.CreateTableTriggers(flow, []string{"id"})
	machine.FlowMap = map[flowcore.FlowNameType]*TrcFlowContext{"Widgets": flow}
	machine.FlowIDMap = map[string]uint64{"Widgets": 1}
	machine.BitLock = bitcore.InitBitMask(1)
	_, updated := machine.CallDBQueryN(&tccore.TrcdbExchange{Flows: []string{"Widgets"}},
		map[string]any{"TrcQuery": "UPDATE testdb.Widgets SET label='updated' WHERE id=42"}, nil, false, "UPDATE", []flowcore.FlowNameType{"Widgets"}, "")
	if !updated {
		t.Fatal("trcdb UPDATE failed")
	}
	_, _, queued, err := trcdb.Query(machine.TierceronEngine, "SELECT changeType FROM testdb.Widgets_Changes", flow.QueryLock)
	if err != nil || len(queued) != 1 || queued[0][0] != ChangeTypeUpdate {
		t.Fatalf("SQL UPDATE was not queued: %v, %v", queued, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	flow.Context = ctx
	flow.FlowStateLock = &sync.RWMutex{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		machine.seedVaultCycle(flow, []string{"id"}, []string{"id"},
			func(_ any, row map[string]any, _ any, _, _ string, _ func(any, map[string]any) (string, []string, [][]any, error)) (string, error) {
				return fmt.Sprintf("/id/%v", row["id"]), nil
			}, nil, false)
	}()
	defer func() { cancel(); <-done }()
	select {
	case value := <-writes:
		if value != "updated" {
			t.Fatalf("Vault received %q, want updated", value)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("queued SQL update did not reach Vault")
	}
}
