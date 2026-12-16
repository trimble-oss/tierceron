package core

import (
	"testing"

	mysql "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/memory"
	"github.com/dolthub/go-mysql-server/sql"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	trcengine "github.com/trimble-oss/tierceron/atrium/trcdb/engine"
	"github.com/trimble-oss/tierceron/buildopts/tcopts"
)

func TestClearedTenantSeedFitsExistingSchema(t *testing.T) {
	previous := tcopts.BuildOptions
	tcopts.BuildOptions = &tcopts.OptionsBuilder{
		CheckIncomingColumnName:      func(string) bool { return false },
		CheckIncomingAliasColumnName: func(string) bool { return false },
	}
	t.Cleanup(func() { tcopts.BuildOptions = previous })
	ctx := sql.NewEmptyContext().WithCurrentDB("testdb")
	database := memory.NewDatabase("testdb")
	schema := sql.NewPrimaryKeySchema(sql.Schema{
		{Name: "tenantId", Type: sql.Text, Source: "TenantConfiguration", PrimaryKey: true},
		{Name: "username", Type: sql.Text, Source: "TenantConfiguration"},
		{Name: "encrypted_password", Type: sql.Text, Source: "TenantConfiguration"},
		{Name: "sessionTimeout", Type: sql.Int64, Source: "TenantConfiguration"},
		{Name: "enterpriseId", Type: sql.Int64, Source: "TenantConfiguration", Nullable: true},
		{Name: "region", Type: sql.Text, Source: "TenantConfiguration"},
	})
	table := memory.NewTable("TenantConfiguration", schema, nil)
	database.AddTable("TenantConfiguration", table)
	machine := &TrcFlowMachineContext{TierceronEngine: &trcengine.TierceronEngine{Database: database, Context: ctx, Engine: mysql.NewDefault(sql.NewDatabaseProvider(database))}}
	flow := &TrcFlowContext{FlowHeader: &flowcore.FlowHeaderType{Name: "TenantConfiguration"}}
	row, err := machine.writeToTableHelper(flow, nil, map[string]string{
		"tenantId": "t", "enterpriseId": "42", "region": "west",
		"username": "", "encrypted_password": "", "sessionTimeout": "000",
	})
	if err != nil {
		t.Fatal(err)
	}
	inserter := table.Inserter(ctx)
	if err := inserter.Insert(ctx, row); err != nil {
		t.Fatalf("cannot insert cleared row into existing schema: %v", err)
	}
	if err := inserter.Close(ctx); err != nil {
		t.Fatal(err)
	}
	_, results, err := machine.TierceronEngine.Engine.Query(ctx, "SELECT tenantId, username, encrypted_password, sessionTimeout, enterpriseId, region FROM TenantConfiguration")
	if err != nil {
		t.Fatal(err)
	}
	defer results.Close(ctx)
	got, err := results.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != "t" || got[1] != "" || got[2] != "" || got[3] != int64(0) || got[4] != int64(42) || got[5] != "west" {
		t.Fatalf("unexpected cleared row: %v", got)
	}
}
