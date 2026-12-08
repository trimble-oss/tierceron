package core

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	mysql "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/memory"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/trimble-oss/tierceron-core/v2/core/coreconfig"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	trcengine "github.com/trimble-oss/tierceron/atrium/trcdb/engine"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	helperkv "github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"
)

func TestSeedVaultIndex(t *testing.T) {
	for _, test := range []struct {
		table string
		index string
	}{
		{table: "TenantConfiguration", index: "tenantId"},
		{table: "KafkaTableConfiguration", index: "SpectrumTableName"},
	} {
		t.Run(test.table, func(t *testing.T) {
			ctx := sql.NewEmptyContext().WithCurrentDB("testdb")
			db := memory.NewDatabase("testdb")
			schema := sql.NewPrimaryKeySchema(sql.Schema{{Name: test.index, Type: sql.Text, Source: test.table, PrimaryKey: true}})
			db.AddTable(test.table, memory.NewTable(test.table, schema, nil))
			machine := &TrcFlowMachineContext{TierceronEngine: &trcengine.TierceronEngine{Database: db, Context: ctx, Engine: mysql.NewDefault(sql.NewDatabaseProvider(db))}}
			flow := &TrcFlowContext{
				FlowHeader: &flowcore.FlowHeaderType{Name: flowcore.FlowNameType(test.table), Source: "TenantDatabase", SourceAlias: "testdb"},
				QueryLock:  &sync.Mutex{},
			}

			listCalls := 0
			err := machine.seedVaultIndex(flow, test.index, func(path string) ([]string, error) {
				listCalls++
				if path != "super-secrets/Index/TenantDatabase/"+test.index {
					t.Fatalf("unexpected index path %q", path)
				}
				return []string{"O'Brien", "other", "other"}, nil
			})
			if err != nil || listCalls != 1 {
				t.Fatalf("seed failed: calls=%d error=%v", listCalls, err)
			}
			columns, rows, err := machine.TierceronEngine.Engine.Query(ctx, "SELECT * FROM `"+test.table+"` ORDER BY `"+test.index+"`")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close(ctx)
			var values []string
			for {
				row, err := rows.Next(ctx)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				values = append(values, row[0].(string))
			}
			if len(columns) != 1 || columns[0].Name != test.index || !reflect.DeepEqual(values, []string{"O'Brien", "other"}) {
				t.Fatalf("unexpected sparse rows: columns=%v values=%v", columns, values)
			}
			wantErr := errors.New("list failed")
			if err := machine.seedVaultIndex(flow, test.index, func(string) ([]string, error) { return nil, wantErr }); !errors.Is(err, wantErr) {
				t.Fatalf("list error was not returned: %v", err)
			}
		})
	}
}

func TestSeedVaultIndexUsesOnlyVaultList(t *testing.T) {
	testSeedVaultIndexUsesOnlyVaultList(t, "TenantConfiguration", "tenantId")
	testSeedVaultIndexUsesOnlyVaultList(t, "KafkaTableConfiguration", "SpectrumTableName")
}

func testSeedVaultIndexUsesOnlyVaultList(t *testing.T, table, index string) {
	t.Helper()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != "GET" || r.URL.Query().Get("list") != "true" || r.URL.Path != "/v1/super-secrets/metadata/dev/Index/TenantDatabase/"+index {
			t.Errorf("unexpected Vault request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":{"keys":["tenant-1/","tenant-2/"]}}`)
	}))
	defer server.Close()
	token, address := "test-token", server.URL
	logger := log.New(io.Discard, "", 0)
	modifier, err := helperkv.NewModifier(true, &token, &address, "dev", nil, false, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer modifier.Close()
	modifier.Env = "dev"
	ctx := sql.NewEmptyContext().WithCurrentDB("testdb")
	db := memory.NewDatabase("testdb")
	schema := sql.NewPrimaryKeySchema(sql.Schema{{Name: index, Type: sql.Text, Source: table, PrimaryKey: true}})
	db.AddTable(table, memory.NewTable(table, schema, nil))
	machine := &TrcFlowMachineContext{
		TrcdbMode:       "sparse",
		DriverConfig:    &config.DriverConfig{CoreConfig: &coreconfig.CoreConfig{Log: logger}},
		TierceronEngine: &trcengine.TierceronEngine{Database: db, Context: ctx, Engine: mysql.NewDefault(sql.NewDatabaseProvider(db))},
	}
	flow := &TrcFlowContext{
		ReadOnly: true, GoMod: modifier, QueryLock: &sync.Mutex{},
		FlowHeader: &flowcore.FlowHeaderType{Name: flowcore.FlowNameType(table), Source: "TenantDatabase", SourceAlias: "testdb"},
	}
	if err := machine.SeedVaultIndex(flow, index); err != nil {
		t.Fatal(err)
	}
	_, rows, err := machine.TierceronEngine.Engine.Query(ctx, "SELECT `"+index+"` FROM `"+table+"` ORDER BY `"+index+"`")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close(ctx)
	var got []string
	for {
		row, err := rows.Next(ctx)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, row[0].(string))
	}
	if requests != 1 || !reflect.DeepEqual(got, []string{"tenant-1", "tenant-2"}) {
		t.Fatalf("unexpected list result: requests=%d rows=%v", requests, got)
	}
}
