package core

import (
	"fmt"
	"sync"
	"testing"
	"time"

	mysql "github.com/dolthub/go-mysql-server"
	"github.com/dolthub/go-mysql-server/memory"
	"github.com/dolthub/go-mysql-server/sql"
	"github.com/glycerine/bchan"
	bitcore "github.com/trimble-oss/tierceron-core/v2/bitlock"
	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	trcdb "github.com/trimble-oss/tierceron/atrium/trcdb"
	trcengine "github.com/trimble-oss/tierceron/atrium/trcdb/engine"
)

func TestWithFlowPersistenceRejectsUnavailableStorage(t *testing.T) {
	machine := &TrcFlowMachineContext{
		FlowMap: map[flowcore.FlowNameType]*TrcFlowContext{
			"ExampleFlow": {},
		},
	}
	callback := func(flowcore.FlowPersistenceContext) error {
		t.Fatal("callback invoked without initialized storage")
		return nil
	}
	for _, flow := range []flowcore.FlowNameType{"", "MissingFlow", "ExampleFlow"} {
		if err := machine.WithFlowPersistence(flow, false, callback); err == nil {
			t.Fatalf("unavailable persistence accepted for %q", flow)
		}
	}
	if err := machine.WithFlowPersistence("ExampleFlow", false, nil); err == nil {
		t.Fatal("nil callback accepted")
	}
	var unavailable *TrcFlowMachineContext
	if err := unavailable.WithFlowPersistence("ExampleFlow", false, callback); err == nil {
		t.Fatal("nil machine accepted")
	}
}

func TestFlowPersistenceRejectsUnauthorizedWrites(t *testing.T) {
	for _, remoteAllowed := range []bool{false, true} {
		context := &flowPersistenceContext{
			flow: &TrcFlowContext{ReadOnly: !remoteAllowed}, writeRemote: false,
		}

		if err := context.WriteRecord("example/record", map[string]any{}); err == nil {
			t.Fatal("remote write accepted without permission")
		}
		if err := context.DeleteRecord("example/record"); err == nil {
			t.Fatal("remote delete accepted without permission")
		}
	}

	context := &flowPersistenceContext{flow: &TrcFlowContext{ReadOnly: true}, writeRemote: true}
	if err := context.WriteRecord("example/record", map[string]any{}); err == nil {
		t.Fatal("remote write accepted for read-only flow")
	}
	if err := context.DeleteRecord("example/record"); err == nil {
		t.Fatal("remote delete accepted for read-only flow")
	}
}

func TestReadOnlyFlowDoesNotSerializeChanges(t *testing.T) {
	machine := &TrcFlowMachineContext{}
	context := &TrcFlowContext{ReadOnly: true}
	if err := machine.vaultPersistPushRemoteChanges(context, nil, nil, true, nil, nil); err != nil {
		t.Fatalf("read-only persistence: %v", err)
	}
}

func TestDisablingOneFlowDoesNotMakeOtherFlowsReadOnly(t *testing.T) {
	enterprise, mysqlFile := &TrcFlowContext{}, &TrcFlowContext{}
	enterprise.DisableBackingStoreWrites()
	if enterprise.ReadOnly || !enterprise.skipVaultWrites || mysqlFile.ReadOnly || mysqlFile.skipVaultWrites {
		t.Fatal("per-flow Vault policy changed another flow or disabled local updates")
	}
	context := &flowPersistenceContext{flow: enterprise, writeRemote: true}
	if err := context.WriteRecord("example/record", map[string]any{}); err == nil {
		t.Fatal("explicit write bypassed the flow's Vault policy")
	}
	if err := context.DeleteRecord("example/record"); err == nil {
		t.Fatal("explicit delete bypassed the flow's Vault policy")
	}
}

func TestDisabledVaultFlowDrainsChangesAndStillPushesRemote(t *testing.T) {
	database := memory.NewDatabase("testdb")
	engine := &trcengine.TierceronEngine{
		Database: database, Context: sql.NewEmptyContext().WithCurrentDB("testdb"),
		Engine: mysql.NewDefault(sql.NewDatabaseProvider(database)),
	}
	lock := &sync.Mutex{}
	run := func(query string) [][]any {
		t.Helper()
		_, _, rows, err := trcdb.Query(engine, query, lock)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return rows
	}
	run("CREATE TABLE testdb.EnterpriseConfig (EnterpriseId BIGINT PRIMARY KEY, pool INT)")
	run("CREATE TABLE testdb.EnterpriseChanges (id BIGINT PRIMARY KEY, changeType TEXT)")
	run("INSERT INTO testdb.EnterpriseConfig VALUES (42, -2)")
	run("INSERT INTO testdb.EnterpriseChanges VALUES (42, 'update')")
	flow := &TrcFlowContext{
		FlowHeader:     &flowcore.FlowHeaderType{Name: "EnterpriseConfig", SourceAlias: "testdb"},
		ChangeFlowName: "EnterpriseChanges", QueryLock: lock,
	}
	flow.DisableBackingStoreWrites()
	machine := &TrcFlowMachineContext{TierceronEngine: engine}
	pushed := 0
	err := machine.vaultPersistPushRemoteChanges(flow, []string{"EnterpriseId"}, []string{"EnterpriseId"}, true,
		func(any, map[string]any, any, string, string, func(any, map[string]any) (string, []string, [][]any, error)) (string, error) {
			t.Fatal("disabled flow attempted to prepare a Vault write")
			return "", nil
		},
		func(_ flowcore.FlowContext, row map[string]any) error {
			if fmt.Sprint(row["EnterpriseId"]) != "42" {
				t.Fatalf("incorrect remote row: %v", row)
			}
			pushed++
			return nil
		})
	if err != nil || pushed != 1 || len(run("SELECT id FROM testdb.EnterpriseChanges")) != 0 {
		t.Fatalf("change was not drained and pushed: pushes=%d error=%v", pushed, err)
	}
}

func TestMysqlFileOffsetWritesNotifyPersistence(t *testing.T) {
	database := memory.NewDatabase("testdb")
	engine := &trcengine.TierceronEngine{
		Database: database, Context: sql.NewEmptyContext().WithCurrentDB("testdb"),
		Engine: mysql.NewDefault(sql.NewDatabaseProvider(database)),
	}
	lock := &sync.Mutex{}
	run := func(query string) [][]any {
		t.Helper()
		_, _, rows, err := trcdb.Query(engine, query, lock)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return rows
	}
	run("CREATE TABLE testdb.MysqlFile (MysqlFilePath VARCHAR(512) PRIMARY KEY, MysqlFileContent TEXT, LastModified TIMESTAMP)")
	run("CREATE TABLE testdb.MysqlFile_Changes (id VARCHAR(512) PRIMARY KEY, changeType TEXT, updateTime TIMESTAMP)")
	channel := bchan.New(1)
	flow := &TrcFlowContext{FlowHeader: &flowcore.FlowHeaderType{Name: "MysqlFile", SourceAlias: "testdb"}, QueryLock: lock}
	machine := &TrcFlowMachineContext{
		TierceronEngine: engine, ChannelMap: map[flowcore.FlowNameType]*bchan.Bchan{"MysqlFile": channel},
		FlowMap:   map[flowcore.FlowNameType]*TrcFlowContext{"MysqlFile": flow},
		FlowIDMap: map[string]uint64{"MysqlFile": 1}, BitLock: bitcore.InitBitMask(1),
	}
	machine.CreateTableTriggers(flow, []string{"MysqlFilePath"})
	for _, step := range []struct{ operation, query, content string }{
		{"INSERT", "INSERT INTO testdb.MysqlFile (MysqlFilePath, MysqlFileContent, LastModified) VALUES ('/store/42/toffset.dat', 'first', NOW()) ON DUPLICATE KEY UPDATE MysqlFileContent=VALUES(MysqlFileContent), LastModified=VALUES(LastModified)", "first"},
		{"INSERT", "INSERT INTO testdb.MysqlFile (MysqlFilePath, MysqlFileContent, LastModified) VALUES ('/store/42/toffset.dat', 'second', NOW()) ON DUPLICATE KEY UPDATE MysqlFileContent=VALUES(MysqlFileContent), LastModified=VALUES(LastModified)", "second"},
		{"UPDATE", "UPDATE testdb.MysqlFile SET MysqlFileContent = 'third' WHERE MysqlFilePath = '/store/42/toffset.dat'", "third"},
	} {
		_, success := machine.CallDBQueryN(&tccore.TrcdbExchange{Flows: []string{"MysqlFile"}},
			map[string]any{"TrcQuery": step.query}, nil, false, step.operation, []flowcore.FlowNameType{"MysqlFile"}, "")
		if !success {
			t.Fatalf("offset change failed: %s", step.query)
		}
		select {
		case <-channel.Ch:
			channel.Clear()
		case <-time.After(time.Second):
			t.Fatalf("offset change did not notify persistence: %s", step.query)
		}
		rows := run("SELECT id, changeType FROM testdb.MysqlFile_Changes")
		if len(rows) != 1 || fmt.Sprint(rows[0][0]) != "/store/42/toffset.dat" {
			t.Fatalf("offset change not queued for persistence after %s: %v", step.query, rows)
		}
		rows = run("SELECT MysqlFileContent FROM testdb.MysqlFile WHERE MysqlFilePath = '/store/42/toffset.dat'")
		if len(rows) != 1 || fmt.Sprint(rows[0][0]) != step.content {
			t.Fatalf("offset content not updated after %s: %v", step.query, rows)
		}
		run("DELETE FROM testdb.MysqlFile_Changes WHERE id = '/store/42/toffset.dat'")
	}
	run("INSERT INTO testdb.MysqlFile (MysqlFilePath, MysqlFileContent, LastModified) VALUES " +
		"('/store/42/toffset.dat', 'reloaded', NOW()), ('/store/42/dbhistory.dat', 'history', NOW()) " +
		"ON DUPLICATE KEY UPDATE MysqlFileContent=VALUES(MysqlFileContent), LastModified=VALUES(LastModified)")
	rows := run("SELECT MysqlFilePath, MysqlFileContent FROM testdb.MysqlFile ORDER BY MysqlFilePath")
	if len(rows) != 2 || fmt.Sprint(rows[0][1]) != "history" || fmt.Sprint(rows[1][1]) != "reloaded" {
		t.Fatalf("snapshot reload did not upsert both files: %v", rows)
	}
	rows = run("SELECT id FROM testdb.MysqlFile_Changes ORDER BY id")
	if len(rows) != 2 || fmt.Sprint(rows[0][0]) != "/store/42/dbhistory.dat" || fmt.Sprint(rows[1][0]) != "/store/42/toffset.dat" {
		t.Fatalf("snapshot reload did not queue both file paths: %v", rows)
	}
}
