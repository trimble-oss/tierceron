package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	sqlememory "github.com/dolthub/go-mysql-server/memory"
	sqle "github.com/dolthub/go-mysql-server/sql"
	sqlee "github.com/dolthub/go-mysql-server/sql/expression"
	"github.com/dolthub/vitess/go/sqltypes"
	"github.com/glycerine/bchan"
	bitcore "github.com/trimble-oss/tierceron-core/v2/bitlock"
	tccore "github.com/trimble-oss/tierceron-core/v2/core"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	coreutil "github.com/trimble-oss/tierceron-core/v2/util"

	cmap "github.com/orcaman/concurrent-map/v2"
	"github.com/trimble-oss/tierceron-core/v2/buildopts/kernelopts"
	"github.com/trimble-oss/tierceron-core/v2/trcshfs/trcshio"
	"github.com/trimble-oss/tierceron/atrium/buildopts/flowcoreopts"
	trcdb "github.com/trimble-oss/tierceron/atrium/trcdb"
	trcengine "github.com/trimble-oss/tierceron/atrium/trcdb/engine"
	"github.com/trimble-oss/tierceron/atrium/trcflow/core/flowcorehelper"
	"github.com/trimble-oss/tierceron/buildopts/coreopts"
	tcopts "github.com/trimble-oss/tierceron/buildopts/tcopts"

	trcdbutil "github.com/trimble-oss/tierceron/pkg/core/dbutil"
	trcvutils "github.com/trimble-oss/tierceron/pkg/core/util"
	"github.com/trimble-oss/tierceron/pkg/trcx/extract"
	xencrypt "github.com/trimble-oss/tierceron/pkg/trcx/xencrypt"
	eUtils "github.com/trimble-oss/tierceron/pkg/utils"
	"github.com/trimble-oss/tierceron/pkg/utils/config"
	helperkv "github.com/trimble-oss/tierceron/pkg/vaulthelper/kv"
	sys "github.com/trimble-oss/tierceron/pkg/vaulthelper/system"
)

type SkipRowError struct {
	Reason string
}

func (e *SkipRowError) Error() string {
	return fmt.Sprintf("Row skipped: %s", e.Reason)
}

// IsSkipRowError - Helper function to check if an error is a SkipRowError
func IsSkipRowError(err error) bool {
	_, ok := err.(*SkipRowError)
	return ok
}

type TrcFlowLock struct {
	QueryLock sync.Mutex // Lock for query execution
	FlowCount atomic.Int64
}

type TrcFlowMachineContext struct {
	InitConfigWG       *sync.WaitGroup
	FlowControllerLock sync.Mutex

	ShellRunner               func(*config.DriverConfig, string, string)
	Region                    string
	Env                       string
	Id                        int // podnumber
	RawTrcdbMode              bool
	TrcdbMode                 string
	FlowControllerInit        bool
	FlowControllerUpdateLock  sync.Mutex
	FlowControllerUpdateAlert chan string
	DriverConfig              *config.DriverConfig
	Vault                     *sys.Vault
	FlumeDbType               flowcore.FlumeDbType
	TierceronEngine           *trcengine.TierceronEngine
	DfsChan                   *chan *tccore.TTDINode // Channel for sending data flow statistics
	FlowChatMsgSenderChan     *chan *tccore.ChatMsg  // Channel for sending flow chat messages
	ExtensionAuthData         map[string]any
	ExtensionAuthDataReloader map[string]any
	GetAdditionalFlowsByState func(teststate string) []flowcore.FlowDefinition
	IsSupportedFlow           func(flowName string) bool // Required
	ShouldLoadRow             func(flowcore.FlowMachineContext, flowcore.FlowContext, map[string]string) (bool, error)
	ChannelMap                map[flowcore.FlowNameType]*bchan.Bchan
	FlowMap                   map[flowcore.FlowNameType]*TrcFlowContext // Map of all running flows for engine
	FlowMapLock               sync.RWMutex
	FlowIDMap                 map[string]uint64
	FlowIDMapLock             sync.RWMutex
	BitLock                   *bitcore.BitLock                          // Bit lock for flow IDs
	FlowLockMap               *cmap.ConcurrentMap[string, *TrcFlowLock] // Map of locks for each query
	PreloadChan               chan PermissionUpdate
	PermissionChan            chan PermissionUpdate // This channel is used to alert for dynamic permissions when tables are loaded
	apiHTTPClients            map[string]*http.Client
	apiHTTPClientsMu          sync.RWMutex
}

var _ flowcore.FlowMachineContext = (*TrcFlowMachineContext)(nil)

func (tfmContext *TrcFlowMachineContext) GetTrcdbMode() string {
	return tfmContext.TrcdbMode
}

func (tfmContext *TrcFlowMachineContext) GetEnv() string {
	return tfmContext.Env
}

func (tfmContext *TrcFlowMachineContext) GetId() int {
	return tfmContext.Id
}

func (tfmContext *TrcFlowMachineContext) GetFlowContext(flowName flowcore.FlowNameType) flowcore.FlowContext {
	tfmContext.FlowMapLock.RLock()
	defer tfmContext.FlowMapLock.RUnlock()
	if flowContext, refOk := tfmContext.FlowMap[flowName]; refOk {
		return flowContext
	} else {
		return nil
	}
}

func (tfmContext *TrcFlowMachineContext) GetFlowID(flowName flowcore.FlowNameType) *uint64 {
	tfmContext.FlowIDMapLock.RLock()
	defer tfmContext.FlowIDMapLock.RUnlock()
	if flowID, ok := tfmContext.FlowIDMap[string(flowName)]; ok {
		return &flowID
	}
	return nil
}

func (tfmContext *TrcFlowMachineContext) SetFlowIDs() {
	tfmContext.FlowMapLock.RLock()
	defer tfmContext.FlowMapLock.RUnlock()
	i := 0
	tfmContext.FlowIDMapLock.Lock()
	defer tfmContext.FlowIDMapLock.Unlock()
	for _, flow := range tfmContext.FlowMap {
		if flow != nil {
			if tfmContext.FlowIDMap == nil {
				tfmContext.FlowIDMap = make(map[string]uint64)
			}
			tfmContext.FlowIDMap[flow.FlowHeader.FlowName()] = 1 << i
			i++
		}
	}
	tfmContext.BitLock = bitcore.InitBitMask(len(tfmContext.FlowIDMap))
	if tfmContext.BitLock == nil {
		tfmContext.Log("Could not initialize bit lock for flow IDs.", errors.New("bit lock initialization failed"))
		return
	}
}

func (tfmContext *TrcFlowMachineContext) LockFlow(flowName flowcore.FlowNameType) {
	tfmContext.FlowMapLock.RLock()
	defer tfmContext.FlowMapLock.RUnlock()
	if tfmContext.FlowLockMap == nil || !tfmContext.FlowLockMap.Has(flowName.FlowName()) {
		return
	}
	tfmContext.BitLock.Lock(tfmContext.FlowIDMap[flowName.FlowName()])
}

func (tfmContext *TrcFlowMachineContext) UnlockFlow(flowName flowcore.FlowNameType) {
	tfmContext.FlowMapLock.RLock()
	defer tfmContext.FlowMapLock.RUnlock()
	if tfmContext.FlowLockMap == nil || !tfmContext.FlowLockMap.Has(flowName.FlowName()) {
		return
	}
	tfmContext.BitLock.Unlock(tfmContext.FlowIDMap[flowName.FlowName()])
}

func (tfmContext *TrcFlowMachineContext) SetFlumeDbType(flumeDBType flowcore.FlumeDbType) {
	tfmContext.FlumeDbType = flumeDBType
}

func (tfmContext *TrcFlowMachineContext) GetFlumeDbType() flowcore.FlumeDbType {
	return tfmContext.FlumeDbType
}

func (tfmContext *TrcFlowMachineContext) GetDatabaseName(flowType flowcore.FlumeDbType) string {
	if tfmContext.TierceronEngine != nil {
		return tfmContext.TierceronEngine.Database.Name()
	} else {
		return ""
	}
}

func (tfmContext *TrcFlowMachineContext) GetTableModifierLock() *sync.Mutex {
	return &tableModifierLock
}

func (tfmContext *TrcFlowMachineContext) TableCollationIdGen(tableName string) any {
	return TableCollationIdGen(tableName)
}

func TableCollationIdGen(tableName string) sqle.CollationID {
	return sqle.CollationID(sqle.Collation_utf8mb4_unicode_ci)
}

func changeTypeColumn(tableName string) *sqle.Column {
	defaultValue, _ := sqle.NewColumnDefaultValue(sqlee.NewLiteral(ChangeTypeUpdate, sqle.Text), sqle.Text, true, false, false)
	return &sqle.Column{Name: ChangeTypeColumnName, Type: sqle.Text, Source: tableName, Default: defaultValue}
}

func (tfmContext *TrcFlowMachineContext) ensureChangeTypeColumn(changeTableName string) error {
	table, ok, err := tfmContext.TierceronEngine.Database.GetTableInsensitive(tfmContext.TierceronEngine.Context, changeTableName)
	if err != nil || !ok {
		return err
	}
	for _, column := range table.Schema() {
		if column.Name == ChangeTypeColumnName {
			return nil
		}
	}
	memoryTable, ok := table.(*sqlememory.Table)
	if !ok {
		return fmt.Errorf("change table %s does not support schema migration", changeTableName)
	}
	return memoryTable.AddColumn(tfmContext.TierceronEngine.Context, changeTypeColumn(changeTableName), nil)
}

func getManualChangeUpsertQuery(databaseName string, changeTableName string, keyColumns []string, changeType string) string {
	placeholders := make([]string, len(keyColumns))
	for index, column := range keyColumns {
		placeholders[index] = ":" + column
	}
	return fmt.Sprintf(
		"INSERT IGNORE INTO %s.%s (%s, %s, updateTime) VALUES (%s, '%s', current_timestamp()) ON DUPLICATE KEY UPDATE %s=VALUES(%s), updateTime=VALUES(updateTime)",
		databaseName,
		changeTableName,
		strings.Join(keyColumns, ","),
		ChangeTypeColumnName,
		strings.Join(placeholders, ","),
		changeType,
		ChangeTypeColumnName,
		ChangeTypeColumnName,
	)
}

func (tfmContext *TrcFlowMachineContext) Init(
	flowMachineInitContext *flowcore.FlowMachineInitContext,
	sdbConnMap map[string]map[string]any,
	tableNames []string,
	additionalFlowNames []flowcore.FlowNameType,
	testFlowNames []flowcore.FlowNameType,
) error {
	sourceDatabaseConnectionsMap = sdbConnMap

	// Set up global signal capture.
	signalChannel = make(chan os.Signal, 1)
	signal.Notify(signalChannel,
		syscall.SIGHUP,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGQUIT)

	tfmContext.GetTableModifierLock().Lock()
	for _, tableName := range tableNames {
		changeTableName := tableName + "_Changes"
		if _, ok, _ := tfmContext.TierceronEngine.Database.GetTableInsensitive(tfmContext.TierceronEngine.Context, changeTableName); !ok {
			tfmContext.LogInfo("Creating tierceron sql table: " + changeTableName)
			err := tfmContext.TierceronEngine.Database.CreateTable(
				tfmContext.TierceronEngine.Context, changeTableName,
				sqle.NewPrimaryKeySchema(sqle.Schema{
					{Name: "id", Type: flowMachineInitContext.GetIdColumnType(tableName).(sqle.Type), Source: changeTableName, PrimaryKey: true},
					changeTypeColumn(changeTableName),
					{Name: "updateTime", Type: sqle.Timestamp, Source: changeTableName},
				}),
				TableCollationIdGen(tableName),
			)
			if err != nil {
				tfmContext.GetTableModifierLock().Unlock()
				tfmContext.Log("Could not create table.", err)
				return err
			}
		} else if err := tfmContext.ensureChangeTypeColumn(changeTableName); err != nil {
			tfmContext.GetTableModifierLock().Unlock()
			tfmContext.Log("Could not migrate change table.", err)
			return err
		}
	}
	tfmContext.GetTableModifierLock().Unlock()
	tfmContext.LogInfo("Tables creation completed.")

	tfmContext.ChannelMap = make(map[flowcore.FlowNameType]*bchan.Bchan)

	for _, table := range tableNames {
		tfmContext.ChannelMap[flowcore.FlowNameType(table)] = bchan.New(1)
	}

	for _, f := range additionalFlowNames {
		tfmContext.ChannelMap[f] = bchan.New(1)
	}

	for _, f := range testFlowNames {
		tfmContext.ChannelMap[f] = bchan.New(1)
	}

	tfmContext.PermissionChan = make(chan PermissionUpdate, 10)
	tfmContextMap[tfmContext.TierceronEngine.Database.Name()+"_"+tfmContext.Env] = tfmContext
	return nil
}

func ColumnTypeConverter(fnt flowcore.FlowColumnType) sqle.Type {
	switch fnt {
	case flowcore.TinyText:
		return sqle.TinyText
	case flowcore.Text:
		return sqle.Text
	case flowcore.MediumText:
		return sqle.MediumText
	case flowcore.LongText:
		return sqle.LongText
	case flowcore.TinyBlob:
		return sqle.TinyBlob
	case flowcore.Blob:
		return sqle.MediumText
	case flowcore.MediumBlob:
		return sqle.MediumBlob
	case flowcore.LongBlob:
		return sqle.LongBlob
	case flowcore.Int8:
		return sqle.Int8
	case flowcore.Uint8:
		return sqle.Uint8
	case flowcore.Int16:
		return sqle.Int16
	case flowcore.Uint16:
		return sqle.Uint16
	case flowcore.Int24:
		return sqle.Int24
	case flowcore.Uint24:
		return sqle.Uint24
	case flowcore.Int32:
		return sqle.Int32
	case flowcore.Uint32:
		return sqle.Uint32
	case flowcore.Int64:
		return sqle.Int64
	case flowcore.Uint64:
		return sqle.Uint64
	case flowcore.Float32:
		return sqle.Float32
	case flowcore.Float64:
		return sqle.Float64
	case flowcore.Timestamp:
		return sqle.Timestamp
	}
	return sqle.Text
}

func (tfmContext *TrcFlowMachineContext) AddTableSchema(tableSchemaI any, tcflowContext flowcore.FlowContext) {
	var tableSchema sqle.PrimaryKeySchema
	if metaSchema, ok := tableSchemaI.([]flowcore.FlowColumn); ok {
		schema := sqle.Schema{}
		for _, col := range metaSchema {
			schema = append(schema, &sqle.Column{
				Name:       col.Name,
				Type:       ColumnTypeConverter(col.Type),
				Source:     col.Source,
				PrimaryKey: col.PrimaryKey,
			})
		}
		tableSchema = sqle.NewPrimaryKeySchema(schema)
	} else if metaSchema, ok := tableSchemaI.(sqle.PrimaryKeySchema); ok {
		tableSchema = metaSchema
	} else {
		tfmContext.Log("Could not add table schema.  Invalid type: "+fmt.Sprintf("%T", tableSchemaI), nil)
		return
	}

	tfContext := tcflowContext.(*TrcFlowContext)
	tableName := tfContext.FlowHeader.TableName()
	// Create table if necessary.
	tfmContext.GetTableModifierLock().Lock()
	if _, ok, _ := tfmContext.TierceronEngine.Database.GetTableInsensitive(tfmContext.TierceronEngine.Context, tableName); !ok {
		//	ii. Init database and tables in local mysql engine instance.
		err := tfmContext.TierceronEngine.Database.CreateTable(tfmContext.TierceronEngine.Context, tableName, tableSchema, TableCollationIdGen(tableName))
		tfmContext.GetTableModifierLock().Unlock()

		if err != nil {
			tfContext.SetFlowState(flowcorehelper.CurrentFlowState{State: -1, SyncMode: "Could not create table.", SyncFilter: ""})
			tfmContext.Log("AddTableSchema could not create table.", err)
		} else {
			if tfContext.FlowHeader.TableName() == flowcore.TierceronControllerFlow.FlowName() {
				tfContext.SetFlowState(flowcorehelper.CurrentFlowState{State: 2, SyncMode: "nosync", SyncFilter: ""})
			} else {
				select {
				case newFlowState := <-tfContext.RemoteDataSource["flowStateController"].(chan flowcore.CurrentFlowState):
					// Send message to set up initial flow state.
					tfContext.SetFlowState(newFlowState)
					if tfContext.GetFlowStateState() == 2 {
						flowChangedChannel := tfmContext.ChannelMap[flowcore.FlowNameType(tfContext.FlowHeader.Name)]
						flowChangedChannel.Bcast(true)
					}
					tfmContext.Log("AddTableSchema Flow ready for use: "+tfContext.FlowHeader.TableName(), nil)
				case <-time.After(15 * time.Second):
					{
						tfContext.SetFlowState(flowcorehelper.CurrentFlowState{State: 0, SyncMode: "nosync", SyncFilter: ""})
						tfmContext.Log("AddTableSchemaFlow ready for use (but inactive due to invalid setup): "+tfContext.FlowHeader.TableName(), nil)
					}
				}
			}
		}
	} else {
		tfmContext.GetTableModifierLock().Unlock()
		tfmContext.Log("Recognized table: "+tfContext.FlowHeader.TableName(), nil)
	}
}

func (tfmContext *TrcFlowMachineContext) CreateTable(name string, schemaI any, collationI any) error {
	schema := schemaI.(sqle.PrimaryKeySchema)
	collation := collationI.(sqle.CollationID)
	return tfmContext.TierceronEngine.Database.CreateTable(tfmContext.TierceronEngine.Context, name, schema, collation)
}

// CreateTableTriggers - set up call back to enable a trigger to track
// whenever a row in a table changes...
func (tfmContext *TrcFlowMachineContext) CreateTableTriggers(tcflowContext flowcore.FlowContext,
	identityColumnNames []string,
) {
	tfContext := tcflowContext.(*TrcFlowContext)
	tfmContext.GetTableModifierLock().Lock()

	// Workaround triggers not firing: 9/30/2022
	tfContext.ChangeIdKeys = identityColumnNames

	// Create triggers
	var updTrigger sqle.TriggerDefinition
	var insTrigger sqle.TriggerDefinition
	var delTrigger sqle.TriggerDefinition
	insTrigger.Name = "tcInsertTrigger_" + tfContext.FlowHeader.TableName()
	updTrigger.Name = "tcUpdateTrigger_" + tfContext.FlowHeader.TableName()
	delTrigger.Name = "tcDeleteTrigger_" + tfContext.FlowHeader.TableName()
	// Prevent duplicate triggers from existing
	existingTriggers, err := tfmContext.TierceronEngine.Database.GetTriggers(tfmContext.TierceronEngine.Context)
	if err != nil {
		tfmContext.GetTableModifierLock().Unlock()
		eUtils.CheckError(tfmContext.DriverConfig.CoreConfig, err, false)
	}

	for _, trigger := range existingTriggers {
		if trigger.Name == insTrigger.Name || trigger.Name == updTrigger.Name || trigger.Name == delTrigger.Name {
			if err := tfmContext.TierceronEngine.Database.DropTrigger(tfmContext.TierceronEngine.Context, trigger.Name); err != nil {
				tfmContext.GetTableModifierLock().Unlock()
				eUtils.CheckError(tfmContext.DriverConfig.CoreConfig, err, false)
				return
			}
		}
	}
	tableName := tfContext.FlowHeader.TableName()
	updTrigger.CreateStatement = getUpdateTrigger(tfmContext.TierceronEngine.Database.Name(), tableName, identityColumnNames)
	insTrigger.CreateStatement = getInsertTrigger(tfmContext.TierceronEngine.Database.Name(), tableName, identityColumnNames)
	delTrigger.CreateStatement = getDeleteTrigger(tfmContext.TierceronEngine.Database.Name(), tableName, identityColumnNames)
	// Wire a Go callback so that any direct SQL write to this table immediately
	// wakes seedVaultCycle without requiring a polling tick.
	if notificationFlowChannel, ok := tfmContext.ChannelMap[flowcore.FlowNameType(tableName)]; ok {
		triggerCallback := func() { notificationFlowChannel.Bcast(true) }
		updTrigger.Callback = triggerCallback
		insTrigger.Callback = triggerCallback
		delTrigger.Callback = triggerCallback
	}
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, updTrigger)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, insTrigger)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, delTrigger)
	tfmContext.GetTableModifierLock().Unlock()
}

// CreateCompositeTableTriggers - set up call back to enable a trigger to track
// whenever a row in a table changes...
func (tfmContext *TrcFlowMachineContext) CreateCompositeTableTriggers(tcflowContext flowcore.FlowContext, iden1 string, iden2 string, insertT func(string, string, string, string) string, updateT func(string, string, string, string) string, deleteT func(string, string, string, string) string) {
	tfContext := tcflowContext.(*TrcFlowContext)
	// Create triggers
	var updTrigger sqle.TriggerDefinition
	var insTrigger sqle.TriggerDefinition
	var delTrigger sqle.TriggerDefinition
	insTrigger.Name = "tcInsertTrigger_" + tfContext.FlowHeader.TableName()
	updTrigger.Name = "tcUpdateTrigger_" + tfContext.FlowHeader.TableName()
	delTrigger.Name = "tcDeleteTrigger_" + tfContext.FlowHeader.TableName()
	// Prevent duplicate triggers from existing
	existingTriggers, err := tfmContext.TierceronEngine.Database.GetTriggers(tfmContext.TierceronEngine.Context)
	if err != nil {
		tfmContext.GetTableModifierLock().Unlock()
		eUtils.CheckError(tfmContext.DriverConfig.CoreConfig, err, false)
	}

	for _, trigger := range existingTriggers {
		if trigger.Name == insTrigger.Name || trigger.Name == updTrigger.Name || trigger.Name == delTrigger.Name {
			if err := tfmContext.TierceronEngine.Database.DropTrigger(tfmContext.TierceronEngine.Context, trigger.Name); err != nil {
				tfmContext.GetTableModifierLock().Unlock()
				eUtils.CheckError(tfmContext.DriverConfig.CoreConfig, err, false)
				return
			}
		}
	}
	updTrigger.CreateStatement = updateT(tfmContext.TierceronEngine.Database.Name(), tfContext.FlowHeader.TableName(), iden1, iden2)
	insTrigger.CreateStatement = insertT(tfmContext.TierceronEngine.Database.Name(), tfContext.FlowHeader.TableName(), iden1, iden2)
	delTrigger.CreateStatement = deleteT(tfmContext.TierceronEngine.Database.Name(), tfContext.FlowHeader.TableName(), iden1, iden2)

	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, updTrigger)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, insTrigger)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, delTrigger)
}

// CreateDataFlowTableTriggers - set up call back to enable a trigger to track
// whenever a row in a table changes...
func (tfmContext *TrcFlowMachineContext) CreateDataFlowTableTriggers(tcflowContext flowcore.FlowContext,
	iden1 string,
	iden2 string,
	iden3 string,
	insertT func(string, string, string, string, string) string,
	updateT func(string, string, string, string, string) string,
	deleteT func(string, string, string, string, string) string,
) {
	tfContext := tcflowContext.(*TrcFlowContext)

	// Create triggers
	var updTrigger sqle.TriggerDefinition
	var insTrigger sqle.TriggerDefinition
	var delTrigger sqle.TriggerDefinition
	insTrigger.Name = "tcInsertTrigger_" + tfContext.FlowHeader.TableName()
	updTrigger.Name = "tcUpdateTrigger_" + tfContext.FlowHeader.TableName()
	delTrigger.Name = "tcDeleteTrigger_" + tfContext.FlowHeader.TableName()
	// Prevent duplicate triggers from existing
	existingTriggers, err := tfmContext.TierceronEngine.Database.GetTriggers(tfmContext.TierceronEngine.Context)
	if err != nil {
		tfmContext.GetTableModifierLock().Unlock()
		eUtils.CheckError(tfmContext.DriverConfig.CoreConfig, err, false)
	}

	for _, trigger := range existingTriggers {
		if trigger.Name == insTrigger.Name || trigger.Name == updTrigger.Name || trigger.Name == delTrigger.Name {
			if err := tfmContext.TierceronEngine.Database.DropTrigger(tfmContext.TierceronEngine.Context, trigger.Name); err != nil {
				tfmContext.GetTableModifierLock().Unlock()
				eUtils.CheckError(tfmContext.DriverConfig.CoreConfig, err, false)
				return
			}
		}
	}
	updTrigger.CreateStatement = updateT(tfmContext.TierceronEngine.Database.Name(), tfContext.FlowHeader.TableName(), iden1, iden2, iden3)
	insTrigger.CreateStatement = insertT(tfmContext.TierceronEngine.Database.Name(), tfContext.FlowHeader.TableName(), iden1, iden2, iden3)
	delTrigger.CreateStatement = deleteT(tfmContext.TierceronEngine.Database.Name(), tfContext.FlowHeader.TableName(), iden1, iden2, iden3)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, updTrigger)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, insTrigger)
	tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, delTrigger)
}

func (tfmContext *TrcFlowMachineContext) GetFlowConfiguration(tcflowContext flowcore.FlowContext,
	flowTemplatePath string,
) (map[string]any, bool) {
	tfContext := tcflowContext.(*TrcFlowContext)
	// Get the flow configuration from vault.
	flowProject, flowService, _, flowConfigTemplatePath := coreutil.GetProjectService("", "trc_templates", flowTemplatePath)
	flowConfigTemplateName := coreutil.GetTemplateFileName(flowConfigTemplatePath, flowService)
	tfContext.GoMod.Reset()
	tfContext.GoMod.SectionKey = "/Restricted/"
	tfContext.GoMod.SectionName = flowService
	if refreshErr := tfContext.Vault.RefreshClient(); refreshErr != nil {
		// Panic situation...  Can't connect to vault... Wait until next cycle to try again.
		tfmContext.Log("Failure to connect to vault.  It may be down...", refreshErr)
		return nil, false
	}
	properties, err := trcvutils.NewProperties(tfmContext.DriverConfig.CoreConfig, tfContext.Vault, tfContext.GoMod, tfmContext.Env, flowProject, flowProject)
	if err != nil {
		return nil, false
	}
	configs, success := properties.GetConfigValues(flowService, flowConfigTemplateName)

	if !success {
		configs, err = tfContext.GoMod.ReadData(tfContext.GoMod.SectionPath)
		if err != nil {
			return nil, false
		}
		return configs, true
	} else {
		return configs, success
	}
}

// seedVaultCycle - looks for changes in TrcDb and seeds vault with changes and pushes them also to remote
//
//	data sources.
func (tfmContext *TrcFlowMachineContext) seedVaultCycle(tcflowContext flowcore.FlowContext,
	identityColumnNames []string,
	indexColumnNames any,
	getIndexedPathExt func(engine any, rowDataMap map[string]any, indexColumnNames any, databaseName string, tableName string, dbCallBack func(any, map[string]any) (string, []string, [][]any, error)) (string, error),
	flowPushRemote func(flowcore.FlowContext, map[string]any) error,
	syncPushRemoteEnabled bool,
) {
	tfContext := tcflowContext.(*TrcFlowContext)
	syncPushRemoteEnabled = syncPushRemoteEnabled || tfContext.GetFlowSyncMode() == "push"
	shouldSyncFunc := func(flowcore.SyncRemoteMode) bool { return false }

	if flowDefinitionContext := tfContext.GetFlowLibraryContext(); flowDefinitionContext != nil {
		if ssF := flowDefinitionContext.ShouldSyncRemote; ssF != nil {
			shouldSyncFunc = ssF
		}
	}

	flowChangedChannel := tfmContext.ChannelMap[flowcore.FlowNameType(tfContext.FlowHeader.Name)]
	//	flowChangedChannel.Bcast(true)

	for {
		select {
		case <-signalChannel:
			tfmContext.Log("Receiving shutdown presumably from vault.", nil)
			if !tfmContext.DriverConfig.CoreConfig.IsEditor {
				tfmContext.vaultPersistPushRemoteChanges(
					tfContext,
					identityColumnNames,
					indexColumnNames,
					syncPushRemoteEnabled || shouldSyncFunc(flowcore.SyncRemoteModeShutdwon),
					getIndexedPathExt,
					flowPushRemote,
				)
				// Chewbacca: This is only 1 flow.  All flows should be persisted before exiting.
			}
			os.Exit(0)
		case <-flowChangedChannel.Ch:
			// Receive notification that a change has occurred in TierceronFlow
			// for a particular flow... This is the end of the message chain
			// where the change is serialized to vault.
			if tfContext.TablesChangesInitted {
				syncPushRemoteEnabled = syncPushRemoteEnabled || shouldSyncFunc(flowcore.SyncRemoteModeFlowDataChanged)
			} else {
				tfContext.TablesChangesInitted = true
			}
			fcc := tfmContext.ChannelMap[flowcore.FlowNameType(tfContext.FlowHeader.Name)]
			if &flowChangedChannel.Ch != &fcc.Ch {
				// TODO: this may no longer be necessary.
				flowChangedChannel.Clear()
				var foundFlowName flowcore.FlowNameType
				for flowName, ch := range tfmContext.ChannelMap {
					if ch == flowChangedChannel {
						foundFlowName = flowName
						break
					}
				}
				correctTfContext := tfmContext.FlowMap[foundFlowName]
				if correctTfContext != nil {
					tfmContext.vaultPersistPushRemoteChanges(
						correctTfContext,
						identityColumnNames,
						indexColumnNames,
						syncPushRemoteEnabled,
						getIndexedPathExt,
						flowPushRemote,
					)
				} else {
					tfmContext.Log(fmt.Sprintf("Could not find flow for channel: %p", flowChangedChannel), nil)
				}
			} else {
				flowChangedChannel.Clear()
				tfmContext.vaultPersistPushRemoteChanges(
					tfContext,
					identityColumnNames,
					indexColumnNames,
					syncPushRemoteEnabled || shouldSyncFunc(flowcore.SyncRemoteModeFlowDataChanged),
					getIndexedPathExt,
					flowPushRemote,
				)
			}
		case <-tfContext.Context.Done():
			tfmContext.Log(fmt.Sprintf("Flow shutdown: %s", tfContext.FlowHeader.Name), nil)
			tfmContext.vaultPersistPushRemoteChanges(
				tfContext,
				identityColumnNames,
				indexColumnNames,
				syncPushRemoteEnabled || shouldSyncFunc(flowcore.SyncRemoteModeShutdwon),
				getIndexedPathExt,
				flowPushRemote,
			)
			if tfContext.Restart {
				tfmContext.Log(fmt.Sprintf("Restarting flow: %s", tfContext.FlowHeader.Name), nil)
				// Reload table from vault...
				go tfmContext.SyncTableCycle(
					tfContext,
					identityColumnNames,
					indexColumnNames,
					getIndexedPathExt,
					flowPushRemote,
					syncPushRemoteEnabled || shouldSyncFunc(flowcore.SyncRemoteModeShutdwon),
				)
				tfContext.Restart = false
			}
			return
		case <-tfContext.ContextNotifyChan:
		}
	}
}

// Seeds TrcDb from vault...  useful during init.
func (tfmContext *TrcFlowMachineContext) seedTrcDBCycle(tfContext *TrcFlowContext,
	_ []string,
	_ any,
	_ func(engine any, rowDataMap map[string]any, indexColumnNames any, databaseName string, tableName string, dbCallBack func(any, map[string]any) (string, []string, [][]any, error)) (string, error),
	_ func(flowcore.FlowContext, map[string]any) error,
	bootStrap bool,
	seedInitCompleteChan chan bool,
) {
	if bootStrap {
		removedTriggers := []sqle.TriggerDefinition{}
		tfmContext.GetTableModifierLock().Lock()
		triggers, err := tfmContext.TierceronEngine.Database.GetTriggers(tfmContext.TierceronEngine.Context)
		if err == nil {
			for _, trigger := range triggers {
				if strings.HasSuffix(trigger.Name, "_"+string(tfContext.FlowHeader.Name)) {
					err := tfmContext.TierceronEngine.Database.DropTrigger(tfmContext.TierceronEngine.Context, trigger.Name)
					if err == nil {
						removedTriggers = append(removedTriggers, trigger)
					}
				}
			}
		}
		tfmContext.GetTableModifierLock().Unlock()

		/*
			tfmContext.seedTrcDBFromChanges(			//Old implementation
				tfContext,								//Templatized approach
				identityColumnName,
				vaultIndexColumnName,
				true,
				getIndexedPathExt,
				flowPushRemote,
				tfmContext.GetTableModifierLock(),
			)
		*/
		seedErr := tfmContext.seedTrcDBFromVault(tfContext, nil)

		tfmContext.GetTableModifierLock().Lock()
		for _, trigger := range removedTriggers {
			tfmContext.TierceronEngine.Database.CreateTrigger(tfmContext.TierceronEngine.Context, trigger)
		}
		tfmContext.GetTableModifierLock().Unlock()
		if seedErr != nil && tfmContext.TrcdbMode == "sparse" && tfContext.CustomSeedTrcDb != nil {
			tfmContext.Log("Sparse Vault index seed failed: "+tfContext.FlowHeader.TableName(), seedErr)
			seedInitCompleteChan <- false
			return
		}
		seedInitCompleteChan <- true
		if importChan, ok := tfContext.RemoteDataSource["vaultImportChannel"].(chan bool); ok {
			importChan <- true
		}
	}

	// Check vault hourly for changes to sync with mysql
	/* TODO: Seed mysql from Vault currently only work on insert level, not update...
	            Before this can be uncommented, the Insert/Update must be implemented.

	   afterTime := time.Duration(time.Hour * 1) // More expensive to test vault for changes.
	                                         // Only check once an hour for changes in vault.
	   flowChangedChannel := tfmContext.ChannelMap[tfContext.Flow]

	   for {
	           select {
	           case <-signalChannel:
	                   eUtils.LogErrorMessage(tfmContext.Config, "Receiving shutdown presumably from vault.", true)
	                   os.Exit(0)
	           case <-flowChangedChannel:
	                   tfmContext.seedTrcDBFromChanges(
	                           tfContext,
	                           identityColumnName,
	                           vaultIndexColumnName,
	                           false,
	                           getIndexedPathExt,
	                           flowPushRemote)
	           case <-time.After(afterTime):
	                   afterTime = time.Minute * 3
	                   eUtils.LogInfo(tfmContext.Config, "3 minutes... checking local mysql for changes for sync with remote and vault.")
	                   tfmContext.seedTrcDBFromChanges(
	                           tfContext,
	                           identityColumnName,
	                           vaultIndexColumnName,
	                           false,
	                           getIndexedPathExt,
	                           flowPushRemote)
	           }
	   }
	*/
}

func (tfmContext *TrcFlowMachineContext) SyncTableCycle(tcflowContext flowcore.FlowContext,
	identityColumnNames []string,
	indexColumnNames any,
	getIndexedPathExt func(engine any, rowDataMap map[string]any, indexColumnNames any, databaseName string, tableName string, dbCallBack func(any, map[string]any) (string, []string, [][]any, error)) (string, error),
	flowPushRemote func(flowcore.FlowContext, map[string]any) error,
	sqlState bool,
) {
	tfContext := tcflowContext.(*TrcFlowContext)

	// 2 rows (on startup always):
	//    1. Flow state... 0,1,2,3   0 - flow stopped, 1 starting up, 2 running, 3 shutting down.
	// 1st row:
	// flowName : tfContext.FlowHeader.TableName()
	// argosid: system
	// flowGroup: System (hardcoded)
	// mode: 2 if flow is stopped, 1 if flow is running.
	//
	// Rows 3-4 is reserved for push or pull external activity.
	// Calls: Init, Update, Finish
	tfContext.Context, tfContext.CancelContext = context.WithCancel(context.Background())
	go func() {
		tfContext.ContextNotifyChan <- true
	}()
	// First row here:

	// tfContext.DataFlowStatistic["FlowState"] = ""
	// tfContext.DataFlowStatistic["flowName"] = ""
	// tfContext.DataFlowStatistic["flume"] = "" //Used to be argosid
	// tfContext.DataFlowStatistic["Flows"] = "" //Used to be flowGroup
	// tfContext.DataFlowStatistic["mode"] = ""
	var dfstat *tccore.TTDINode = nil
	if tfContext.WantsInitNotify && tfContext.FlowHeader.TableName() != flowcore.TierceronControllerFlow.FlowName() {
		dfstat = tccore.InitDataFlow(nil, tfContext.FlowHeader.TableName(), true) // Initializing dataflow
		if tfContext.GetFlowStateAlias() != "" {
			dfstat.UpdateDataFlowStatistic("Flows", tfContext.GetFlowStateAlias(), "Loading", "1", 1, tfmContext.Log)
		} else {
			dfstat.UpdateDataFlowStatistic("Flows", tfContext.FlowHeader.TableName(), "Loading", "1", 1, tfmContext.Log)
		}
	}
	// Do we need to account for that here?
	var seedInitComplete chan bool = make(chan bool, 1)
	// if it's in sync complete on startup, reset the mode to pullcomplete.
	if tfContext.GetFlowSyncMode() == "pullsynccomplete" {
		tfContext.SetFlowSyncMode("pullcomplete")
		if stateUpdateChannel, ok := tfContext.GetRemoteDataSourceAttribute("flowStateReceiver").(chan flowcorehelper.FlowStateUpdate); ok {
			go func(suc chan flowcorehelper.FlowStateUpdate, tfc *TrcFlowContext) {
				suc <- flowcorehelper.FlowStateUpdate{FlowName: tfc.FlowHeader.TableName(), StateUpdate: "2", SyncFilter: tfc.GetFlowStateSyncFilterRaw(), SyncMode: "pullcomplete"}
			}(stateUpdateChannel, tfContext)
		}
	}

	if _, ok := tfContext.RemoteDataSource["connection"].(*sql.DB); !ok {
		flowPushRemote = nil
	}
	if !tfContext.Restart {
		go tfmContext.seedTrcDBCycle(tfContext, identityColumnNames, indexColumnNames, getIndexedPathExt, flowPushRemote, true, seedInitComplete)
	} else {
		seedInitComplete <- true
	}
	if !<-seedInitComplete {
		tfContext.SetFlowState(flowcorehelper.CurrentFlowState{State: -1, SyncMode: "sparse seed failed"})
		tfContext.CancelTheContext()
		tfmContext.FlowControllerLock.Lock()
		if tfmContext.InitConfigWG != nil {
			tfmContext.InitConfigWG.Done()
		}
		tfmContext.FlowControllerLock.Unlock()
		return
	}
	if tfContext.WantsInitNotify && tfContext.FlowHeader.TableName() != flowcore.TierceronControllerFlow.FlowName() {
		if tfContext.GetFlowStateAlias() != "" {
			dfstat.UpdateDataFlowStatistic("Flows", tfContext.GetFlowStateAlias(), "Load complete", "2", 1, tfmContext.Log)
		} else {
			dfstat.UpdateDataFlowStatistic("Flows", tfContext.FlowHeader.TableName(), "Load complete", "2", 1, tfmContext.Log)
		}
	}

	// Second row here
	// Not sure if necessary to copy entire ReportStatistics method
	if tfContext.WantsInitNotify && tfContext.FlowHeader.TableName() != flowcore.TierceronControllerFlow.FlowName() {
		tenantIndexPath, tenantDFSIdPath := coreopts.BuildOptions.GetDFSPathName()
		dsc, _, err := dfstat.GetDeliverStatCtx()
		if err == nil {
			dfstat.FinishStatistic("flume", tenantIndexPath, tenantDFSIdPath, tfmContext.DriverConfig.CoreConfig.Log, false, dsc)

			tenantIndexPath, tenantDFSIdPath := coreopts.BuildOptions.GetDFSPathName()
			if len(tenantIndexPath) == 0 || len(tenantDFSIdPath) == 0 {
				tfmContext.DriverConfig.CoreConfig.Log.Println("GetDFSPathName returned an empty index path value.")
				return
			}
			DeliverStatistic(tfmContext, tfContext, tfContext.GoMod, dfstat, "flume", tenantIndexPath, tenantDFSIdPath, tfmContext.DriverConfig.CoreConfig.Log, !tfContext.ReadOnly)
			tfmContext.DriverConfig.CoreConfig.Log.Printf("Delivered dataflow statistic: %s\n", dfstat.Name)
		} else {
			tfmContext.Log("deliver stat ctx extraction error: "+tfContext.FlowHeader.TableName(), err)
		}
	}

	// df.FinishStatistic(tfmContext, tfContext, tfContext.GoMod, ...)
	tfmContext.FlowControllerLock.Lock()
	if tfmContext.InitConfigWG != nil {
		tfmContext.InitConfigWG.Done()
	}
	tfmContext.FlowControllerLock.Unlock()
	if tfContext.WantsInitNotify && tfmContext.rawTrcdbModeEnabled() {
		tfContext.NotifyFlowComponentLoaded()
	}
	if tfContext.WantsInitNotify { // Alert interface that the table is ready for permissions
		tfContext.WantsInitNotify = false
		tfContext.Preloaded = true
		tfContext.TablesChangesInitted = false
		go func() {
			tfmContext.PreloadChan <- PermissionUpdate{tfContext.FlowHeader.TableName(), tfContext.GetFlowStateState()}
		}()
		go func() {
			tfmContext.PermissionChan <- PermissionUpdate{tfContext.FlowHeader.TableName(), tfContext.GetFlowStateState()}
		}()
	} else if tfContext.GetFlowStateState() == 2 {
		tfmContext.Log("SyncTableCycle Flow ready for use: "+tfContext.FlowHeader.TableName(), nil)
	} else {
		tfmContext.Log("SyncTableCycle Unexpected flow state: "+tfContext.FlowHeader.TableName(), nil)
	}

	go tfmContext.seedVaultCycle(tfContext, identityColumnNames, indexColumnNames, getIndexedPathExt, flowPushRemote, sqlState)
}

func (tfmContext *TrcFlowMachineContext) SelectFlowChannel(tcflowContext flowcore.FlowContext) any {
	tfContext := tcflowContext.(*TrcFlowContext)
	if notificationFlowChannel, ok := tfmContext.ChannelMap[flowcore.FlowNameType(tfContext.FlowHeader.Name)]; ok {
		result := <-notificationFlowChannel.Ch
		notificationFlowChannel.BcastAck()
		return result
	}
	tfmContext.Log("Could not find channel for flow.", nil)

	return nil
}

func (tfmContext *TrcFlowMachineContext) BcastFlowChannel(tcflowContext flowcore.FlowContext, changed bool) {
	tfContext := tcflowContext.(*TrcFlowContext)
	if notificationFlowChannel, ok := tfmContext.ChannelMap[flowcore.FlowNameType(tfContext.FlowHeader.Name)]; ok {
		notificationFlowChannel.Bcast(changed)
	}
	tfmContext.Log("Could not find channel for flow.", nil)
}

func (tfmContext *TrcFlowMachineContext) GetAuthExtended(getExtensionAuthComponents func(config map[string]any) map[string]any, refresh bool) (map[string]any, error) {
	if tfmContext.ExtensionAuthData != nil && !refresh {
		return tfmContext.ExtensionAuthData, nil
	}
	var authErr error
	driverConfig := tfmContext.ExtensionAuthDataReloader["config"].(*config.DriverConfig)
	extensionAuthComponents := getExtensionAuthComponents(tfmContext.ExtensionAuthDataReloader["identityConfig"].(map[string]any))
	httpClient, err := helperkv.CreateHTTPClient(false, extensionAuthComponents["authDomain"].(string), driverConfig.CoreConfig.Env, false)
	if httpClient != nil {
		defer httpClient.CloseIdleConnections()
	}
	if err != nil {
		eUtils.LogErrorObject(driverConfig.CoreConfig, err, false)
		return nil, err
	}
	tfmContext.ExtensionAuthData, _, authErr = trcvutils.GetJSONFromClientByPost(driverConfig.CoreConfig, httpClient, extensionAuthComponents["authHeaders"].(map[string]string), extensionAuthComponents["authUrl"].(string), extensionAuthComponents["bodyData"].(io.Reader))

	return tfmContext.ExtensionAuthData, authErr
}

// CallDBQueryN executes SQL across the specified flows. The INSERT operation also
// accepts REPLACE statements; the SQL engine determines the write semantics.
func (tfmContext *TrcFlowMachineContext) CallDBQueryN(trcdbExchange *tccore.TrcdbExchange,
	queryMap map[string]any,
	bindingsI map[string]any, // Optional param
	success bool,
	operation string,
	flowNotifications []flowcore.FlowNameType, // On successful completion, which flows to notify.
	flowtestState string,
) (*tccore.TrcdbExchange, bool) {
	// Chewbacca:
	if len(trcdbExchange.Flows) == 0 {
		tfmContext.Log("No flow names provided for CallDBQueryN.", errors.New("no flow names provided for CallDBQueryN"))
		return nil, false
	}

	if tfmContext.BitLock == nil {
		tfmContext.Log("BitLock is not initialized for CallDBQueryN.", errors.New("bitLock is not initialized"))
		return nil, false
	}
	var queryMask uint64 = 0
	for _, flowName := range trcdbExchange.Flows {
		flowID := tfmContext.GetFlowID(flowcore.FlowNameType(flowName))
		if flowID != nil {
			queryMask = queryMask ^ *flowID
		} else {
			tfmContext.Log("Could not find flow ID for flow: "+string(flowName), errors.New("could not find flow ID for flow"))
			return nil, false
		}
	}

	if queryMap["TrcQuery"].(string) == "" {
		return nil, false
	}
	switch operation {
	case "INSERT":
		var tableName string
		var matrix [][]any
		var err error

		if len(trcdbExchange.Flows) != 1 {
			tfmContext.Log("CallDBQueryN for INSERT: Expected only one flow name, got multiple.", errors.New("expected only one flow name"))
			return nil, false
		}
		tfContext := tfmContext.GetFlowContext(flowcore.FlowNameType(trcdbExchange.Flows[0])).(*TrcFlowContext)

		if bindingsI == nil {
			tableName, _, matrix, err = trcdb.QueryN(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), queryMask, *tfmContext.BitLock)
			success = err == nil && tableName == "ok"
		} else {
			bindings := convertUntypedExpressionMap(bindingsI)
			if bindings == nil {
				return nil, false
			}

			tableName, _, _, err := trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), bindings, queryMask, *tfmContext.BitLock)
			if err == nil && tableName == "ok" {
				success = true
				matrix = append(matrix, []any{})
			}
		}
		if err != nil {
			tfmContext.Log("query error", err)
		}
		if success {

			// If triggers are ever fixed, this can be removed.
			if changeIDValue, changeIDValueOk := queryMap["TrcChangeId"].(string); changeIDValueOk {
				changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, []string{"id"}, ChangeTypeInsert)
				bindings := map[string]sqle.Expression{
					"id": sqlee.NewLiteral(changeIDValue, sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, changeQuery, bindings, queryMask, *tfmContext.BitLock)
				if err != nil {
					tfmContext.Log("Failed to insert changes for INSERT.", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 2 {
				if changeIDCols, changeIDColOk := queryMap["TrcChangeCol"].([]string); changeIDColOk && len(changeIDCols) == 2 {
					changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, changeIDCols, ChangeTypeInsert)
					bindings := map[string]sqle.Expression{
						changeIDCols[0]: sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
						changeIDCols[1]: sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					}
					_, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, changeQuery, bindings, queryMask, *tfmContext.BitLock)
					if err != nil {
						tfmContext.Log("Failed to insert changes for INSERT - 2A.", err)
					}
				} else {
					tfmContext.Log("Failed to find changed column Ids for INSERT - 2A", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 3 {
				changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), "DataFlowStatistics_Changes", []string{flowcoreopts.DataflowTestNameColumn, flowcoreopts.DataflowTestIdColumn, flowcoreopts.DataflowTestStateCodeColumn}, ChangeTypeInsert)
				bindings := map[string]sqle.Expression{
					flowcoreopts.DataflowTestNameColumn:      sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestIdColumn:        sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestStateCodeColumn: sqlee.NewLiteral(changeIDValues[2], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, changeQuery, bindings, queryMask, *tfmContext.BitLock)
				if err != nil {
					tfmContext.Log("Failed to insert dfs changes for INSERT.", err)
				}
			}

			if len(flowNotifications) > 0 {
				// look up channels and notify them too.
				for _, flowNotification := range flowNotifications {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[flowNotification]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
			// If this is a test...  Also inject notifications appropriately.
			if flowtestState != "" {
				additionalTestFlows := tfmContext.GetAdditionalFlowsByState(flowtestState)
				for _, flow := range additionalTestFlows {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[flow.FlowHeader.FlowNameType()]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
		}
	case "DELETE":
		fallthrough
	case "UPDATE":
		var tableName string
		var matrix [][]any
		var err error
		if len(trcdbExchange.Flows) != 1 {
			tfmContext.Log("CallDBQueryN for INSERT: Expected only one flow name, got multiple.", errors.New("expected only one flow name"))
			return nil, false
		}
		tfContext := tfmContext.GetFlowContext(flowcore.FlowNameType(trcdbExchange.Flows[0])).(*TrcFlowContext)

		if bindingsI == nil {
			tableName, _, matrix, err = trcdb.QueryN(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), queryMask, *tfmContext.BitLock)
			if err == nil && tableName == "ok" {
				success = true
				matrix = append(matrix, []any{})
			} else if len(matrix) == 0 {
				success = false
			}
		} else {
			bindings := convertUntypedExpressionMap(bindingsI)
			if bindings == nil {
				return nil, false
			}

			tableName, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), bindings, queryMask, *tfmContext.BitLock)
			if err == nil && tableName == "ok" {
				success = true
				matrix = append(matrix, []any{})
				tfmContext.Log("UPDATE successful.", nil)
			} else {
				tfmContext.Log("UPDATE failed.", nil)
			}
		}

		if err != nil {
			tfmContext.Log("query update error", err)
		}
		if success && (len(matrix) > 0 || tableName != "") {
			changeType := strings.ToLower(operation)
			// If triggers are ever fixed, this can be removed.
			if changeIDValue, changeIDValueOk := queryMap["TrcChangeId"].(string); changeIDValueOk {
				var changeQuery string
				if strings.Contains(tfContext.ChangeFlowName, flowcore.TierceronControllerFlow.FlowName()) {
					changeQuery = getManualChangeUpsertQuery("FlumeDatabase", tfContext.ChangeFlowName, []string{"id"}, changeType)
				} else {
					changeQuery = getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, []string{"id"}, changeType)
				}
				bindings := map[string]sqle.Expression{
					"id": sqlee.NewLiteral(changeIDValue, sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, changeQuery, bindings, queryMask, *tfmContext.BitLock)
				if err != nil {
					tfmContext.Log("Failed to insert changes for UPDATE.", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 2 {
				if changeIDCols, changeIDColOk := queryMap["TrcChangeCol"].([]string); changeIDColOk && len(changeIDCols) == 2 {
					changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, changeIDCols, changeType)
					bindings := map[string]sqle.Expression{
						changeIDCols[0]: sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
						changeIDCols[1]: sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					}
					_, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, changeQuery, bindings, queryMask, *tfmContext.BitLock)
					if err != nil {
						tfmContext.Log("Failed to insert changes for UPDATE - 2A.", err)
					}
				} else {
					tfmContext.Log("Failed to find changed column Ids for UPDATE - 2A", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 3 {
				changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), "DataFlowStatistics_Changes", []string{flowcoreopts.DataflowTestNameColumn, flowcoreopts.DataflowTestIdColumn, flowcoreopts.DataflowTestStateCodeColumn}, changeType)
				bindings := map[string]sqle.Expression{
					flowcoreopts.DataflowTestNameColumn:      sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestIdColumn:        sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestStateCodeColumn: sqlee.NewLiteral(changeIDValues[2], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindingsN(tfmContext.TierceronEngine, changeQuery, bindings, queryMask, *tfmContext.BitLock)
				if err != nil {
					tfmContext.Log("Failed to insert dfs changes for UPDATE.", err)
				}
			}

			if len(flowNotifications) > 0 {
				// look up channels and notify them too.
				for _, flowNotification := range flowNotifications {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[flowNotification]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
			// If this is a test...  Also inject notifications appropriately.
			if flowtestState != "" {
				additionalFlows := tfmContext.GetAdditionalFlowsByState(flowtestState)
				for _, flow := range additionalFlows {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[flow.FlowHeader.FlowNameType()]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
		}
	case "SELECT":
		_, _, matrixChangedEntries, err := trcdb.QueryN(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), queryMask, *tfmContext.BitLock)
		if err == nil {
			success = true
		}

		if err != nil {
			tfmContext.Log("query select error", err)
		} else {
			if tfmContext.GetId() > 0 && len(matrixChangedEntries) == 0 {
				for _, flowName := range trcdbExchange.Flows {
					if flowCacheHint, hasFlowCacheHint := tfmContext.FlowMap[flowcore.FlowNameType(flowName)]; hasFlowCacheHint {
						if filteredIndexProvidedValues, hasKeyHint := trcdbExchange.FlowCacheKeyHints[flowName]; hasKeyHint {
							err := tfmContext.seedTrcDBFromVault(flowCacheHint, filteredIndexProvidedValues)
							if err == nil {
								_, _, matrixChangedEntries, _ = trcdb.QueryN(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), queryMask, *tfmContext.BitLock)
							}
						}
					}
				}
			}
		}
		if tfmContext.ShellRunner != nil && len(trcdbExchange.ExecTrcsh) > 0 && len(trcdbExchange.Request.Rows) > 0 {
			// If this is a trcsh query, then we need to execute it.
			// This is a special case where we are not expecting any changes.
			// We just want to return the results of the query.
			if len(matrixChangedEntries) > 0 {
				tfmContext.Log("Executing trcsh query: "+queryMap["TrcQuery"].(string), nil)
				for _, entry := range matrixChangedEntries {
					tfmContext.Log("Trcsh result: "+fmt.Sprintf("%v", entry), nil)
				}

				driverConfig := config.DriverConfig{
					OutputMemCache:    true,
					ReadMemCache:      true,
					SubOutputMemCache: true,
					MemFs:             trcdbExchange.Request.Rows[0][0].(trcshio.MemoryFileSystem),
					CoreConfig:        tfmContext.DriverConfig.CoreConfig, // Use shared core config.
				}
				tfmContext.ShellRunner(&driverConfig, matrixChangedEntries[0][1].(string), trcdbExchange.ExecTrcsh)
			} else {
				tfmContext.Log("No results for trcsh query: "+queryMap["TrcQuery"].(string), nil)
			}
		}
		trcdbExchange.Response = tccore.TrcdbResponse{
			Rows:    matrixChangedEntries,
			Success: success,
		}
		return trcdbExchange, success
	}
	return nil, success
}

// CallDBQuery - make a call on Call back to insert or update using the provided query.
// The INSERT operation also accepts REPLACE statements.
// If this is expected to result in a change to an existing table, then trigger
// something to the changed channel.
func (tfmContext *TrcFlowMachineContext) CallDBQuery(tcflowContext flowcore.FlowContext,
	queryMap map[string]any,
	bindingsI map[string]any, // Optional param
	success bool,
	operation string,
	flowNotifications []flowcore.FlowNameType, // On successful completion, which flows to notify.
	flowtestState string,
) ([][]any, bool) {
	tfContext := tcflowContext.(*TrcFlowContext)

	if queryMap["TrcQuery"].(string) == "" {
		return nil, false
	}
	switch operation {
	case "INSERT":
		var tableName string
		var matrix [][]any
		var err error
		if bindingsI == nil {
			tableName, _, matrix, err = trcdb.Query(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), tfContext.QueryLock)
			success = err == nil && tableName == "ok"
		} else {
			bindings := convertUntypedExpressionMap(bindingsI)
			if bindings == nil {
				return nil, false
			}

			tableName, _, _, err := trcdb.QueryWithBindings(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), bindings, tfContext.QueryLock)

			if err == nil && tableName == "ok" {
				success = true
				matrix = append(matrix, []any{})
			}
		}
		if err != nil {
			tfmContext.Log("query error", err)
		}
		if success && len(matrix) > 0 {

			// If triggers are ever fixed, this can be removed.
			if changeIDValue, changeIDValueOk := queryMap["TrcChangeId"].(string); changeIDValueOk {
				changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, []string{"id"}, ChangeTypeInsert)
				bindings := map[string]sqle.Expression{
					"id": sqlee.NewLiteral(changeIDValue, sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, changeQuery, bindings, tfContext.QueryLock)
				if err != nil {
					tfmContext.Log("Failed to insert changes for INSERT.", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 2 {
				if changeIDCols, changeIDColOk := queryMap["TrcChangeCol"].([]string); changeIDColOk && len(changeIDCols) == 2 {
					changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, changeIDCols, ChangeTypeInsert)
					bindings := map[string]sqle.Expression{
						changeIDCols[0]: sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
						changeIDCols[1]: sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					}
					_, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, changeQuery, bindings, tfContext.QueryLock)
					if err != nil {
						tfmContext.Log("Failed to insert changes for INSERT - 2A.", err)
					}
				} else {
					tfmContext.Log("Failed to find changed column Ids for INSERT - 2A", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 3 {
				changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), "DataFlowStatistics_Changes", []string{flowcoreopts.DataflowTestNameColumn, flowcoreopts.DataflowTestIdColumn, flowcoreopts.DataflowTestStateCodeColumn}, ChangeTypeInsert)
				bindings := map[string]sqle.Expression{
					flowcoreopts.DataflowTestNameColumn:      sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestIdColumn:        sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestStateCodeColumn: sqlee.NewLiteral(changeIDValues[2], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, changeQuery, bindings, tfContext.QueryLock)
				if err != nil {
					tfmContext.Log("Failed to insert dfs changes for INSERT.", err)
				}
			}

			if len(flowNotifications) > 0 {
				// look up channels and notify them too.
				for _, flowNotification := range flowNotifications {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[flowNotification]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
			// If this is a test...  Also inject notifications appropriately.
			if flowtestState != "" {
				additionalFlows := tfmContext.GetAdditionalFlowsByState(flowtestState)
				for _, additionalFlow := range additionalFlows {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[additionalFlow.FlowHeader.FlowNameType()]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
		}
	case "DELETE":
		fallthrough
	case "UPDATE":
		var tableName string
		var matrix [][]any
		var err error

		if bindingsI == nil {
			tableName, _, matrix, err = trcdb.Query(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), tfContext.QueryLock)
			if err == nil && tableName == "ok" {
				success = true
				matrix = append(matrix, []any{})
			} else if len(matrix) == 0 {
				success = false
			}
		} else {
			bindings := convertUntypedExpressionMap(bindingsI)
			if bindings == nil {
				return nil, false
			}

			tableName, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), bindings, tfContext.QueryLock)
			if err == nil && tableName == "ok" {
				success = true
				matrix = append(matrix, []any{})
				tfmContext.Log("UPDATE successful.", nil)
			} else {
				tfmContext.Log("UPDATE failed.", nil)
			}
		}

		if err != nil {
			tfmContext.Log("query update error", err)
		}
		if success && (len(matrix) > 0 || tableName != "") {
			changeType := strings.ToLower(operation)
			// If triggers are ever fixed, this can be removed.
			if changeIDValue, changeIDValueOk := queryMap["TrcChangeId"].(string); changeIDValueOk {
				var changeQuery string
				if strings.Contains(tfContext.ChangeFlowName, flowcore.TierceronControllerFlow.FlowName()) {
					changeQuery = getManualChangeUpsertQuery("FlumeDatabase", tfContext.ChangeFlowName, []string{"id"}, changeType)
				} else {
					changeQuery = getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, []string{"id"}, changeType)
				}
				bindings := map[string]sqle.Expression{
					"id": sqlee.NewLiteral(changeIDValue, sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, changeQuery, bindings, tfContext.QueryLock)
				if err != nil {
					tfmContext.Log("Failed to insert changes for UPDATE.", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 2 {
				if changeIDCols, changeIDColOk := queryMap["TrcChangeCol"].([]string); changeIDColOk && len(changeIDCols) == 2 {
					changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), tfContext.ChangeFlowName, changeIDCols, changeType)
					bindings := map[string]sqle.Expression{
						changeIDCols[0]: sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
						changeIDCols[1]: sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					}
					_, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, changeQuery, bindings, tfContext.QueryLock)
					if err != nil {
						tfmContext.Log("Failed to insert changes for UPDATE - 2A.", err)
					}
				} else {
					tfmContext.Log("Failed to find changed column Ids for UPDATE - 2A", err)
				}
			} else if changeIDValues, changeIDValueOk := queryMap["TrcChangeId"].([]string); changeIDValueOk && len(changeIDValues) == 3 {
				changeQuery := getManualChangeUpsertQuery(coreopts.BuildOptions.GetDatabaseName(flowcore.TrcDb), "DataFlowStatistics_Changes", []string{flowcoreopts.DataflowTestNameColumn, flowcoreopts.DataflowTestIdColumn, flowcoreopts.DataflowTestStateCodeColumn}, changeType)
				bindings := map[string]sqle.Expression{
					flowcoreopts.DataflowTestNameColumn:      sqlee.NewLiteral(changeIDValues[0], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestIdColumn:        sqlee.NewLiteral(changeIDValues[1], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
					flowcoreopts.DataflowTestStateCodeColumn: sqlee.NewLiteral(changeIDValues[2], sqle.MustCreateStringWithDefaults(sqltypes.VarChar, 200)),
				}
				_, _, _, err = trcdb.QueryWithBindings(tfmContext.TierceronEngine, changeQuery, bindings, tfContext.QueryLock)
				if err != nil {
					tfmContext.Log("Failed to insert dfs changes for UPDATE.", err)
				}
			}

			if len(flowNotifications) > 0 {
				// look up channels and notify them too.
				for _, flowNotification := range flowNotifications {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[flowNotification]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
			// If this is a test...  Also inject notifications appropriately.
			if flowtestState != "" {
				additionalFlows := tfmContext.GetAdditionalFlowsByState(flowtestState)
				for _, additionalFlow := range additionalFlows {
					if notificationFlowChannel, ok := tfmContext.ChannelMap[additionalFlow.FlowHeader.FlowNameType()]; ok {
						notificationFlowChannel.Bcast(true)
					}
				}
			}
		}
	case "SELECT":
		_, _, matrixChangedEntries, err := trcdb.Query(tfmContext.TierceronEngine, queryMap["TrcQuery"].(string), tfContext.QueryLock)
		if err != nil {
			tfmContext.Log("query select error", err)
		}
		return matrixChangedEntries, success
	}
	return nil, success
}

func convertUntypedExpressionMap(bindingsI map[string]any) map[string]sqle.Expression {
	bindings := make(map[string]sqle.Expression, len(bindingsI))
	for k, v := range bindingsI {
		// Assert to MyType
		if typedVal, ok := v.(sqle.Expression); ok {
			bindings[k] = typedVal
		} else {
			return nil
		}
	}
	return bindings
}

// GetDbConn - open a database connection to the provided source using provided
// source configurations.
func (tfmContext *TrcFlowMachineContext) GetDbConn(tcflowContext flowcore.FlowContext,
	dbUrl string,
	username string,
	sourceDBConfig map[string]any,
) (any, error) {
	tfContext := tcflowContext.(*TrcFlowContext)
	return trcdbutil.OpenDirectConnection(tfmContext.DriverConfig, tfContext.GoMod, dbUrl,
		username,
		func() (string, error) {
			return coreopts.BuildOptions.DecryptSecretConfig(sourceDBConfig, sourceDatabaseConnectionsMap[tfContext.RemoteDataSource["dbsourceregion"].(string)])
		})
}

func (tfmContext *TrcFlowMachineContext) GetCacheRefreshSqlConn(tcflowContext flowcore.FlowContext, region string) (any, error) {
	tfContext := tcflowContext.(*TrcFlowContext)
	var sqlConn any
	if regionSource, ok := tfContext.RemoteDataSource["region-"+region].(map[string]any); ok {
		sqlConn = regionSource["connection"]
		if sqlConn == nil || sqlConn.(*sql.DB) == nil {
			dbsourceConn, err := trcdbutil.OpenDirectConnection(tfmContext.DriverConfig, tfContext.GoMod, regionSource["dbsourceurl"].(string), regionSource["dbsourceuser"].(string),
				func() (string, error) {
					if _, ok := regionSource["dbsourcepassword"].(string); ok {
						return url.QueryEscape(regionSource["dbsourcepassword"].(string)), nil
					} else {
						return "", errors.New("missing password")
					}
				})
			if err != nil {
				return nil, err
			}
			regionSource["connection"] = dbsourceConn
			sqlConn = dbsourceConn
		}
	}
	return sqlConn, nil
}

// CallAPI - utilizing provided api auth headers, endpoint, and body data
// this CB makes a call on behalf of the caller and returns a map
// representation of json data provided by the endpoint.
func (tfmContext *TrcFlowMachineContext) CallAPI(apiAuthHeaders map[string]string, host string, apiEndpoint string, bodyData io.Reader, getOrPost bool) (map[string]any, int, error) {
	tfmContext.apiHTTPClientsMu.RLock()
	httpClient := tfmContext.apiHTTPClients[host]
	tfmContext.apiHTTPClientsMu.RUnlock()

	if httpClient == nil {
		var err error
		httpClient, err = helperkv.CreateHTTPClient(false, host, tfmContext.Env, false)
		if err != nil {
			return nil, -1, err
		}
		tfmContext.apiHTTPClientsMu.Lock()
		if tfmContext.apiHTTPClients == nil {
			tfmContext.apiHTTPClients = make(map[string]*http.Client)
		}
		tfmContext.apiHTTPClients[host] = httpClient
		tfmContext.apiHTTPClientsMu.Unlock()
	}
	if getOrPost {
		return trcvutils.GetJSONFromClientByGet(tfmContext.DriverConfig.CoreConfig, httpClient, apiAuthHeaders, apiEndpoint, bodyData)
	}
	return trcvutils.GetJSONFromClientByPost(tfmContext.DriverConfig.CoreConfig, httpClient, apiAuthHeaders, apiEndpoint, bodyData)
}

func (tfmContext *TrcFlowMachineContext) SetEncryptionSecret() {
	xencrypt.SetEncryptionSecret(tfmContext.DriverConfig)
}

func (tfmContext *TrcFlowMachineContext) ProcessFlow(
	tcflowContext flowcore.FlowContext,
	processFlowController func(tfmContext flowcore.FlowMachineContext, tfContext flowcore.FlowContext) error,
	vaultDatabaseConfig map[string]any, // TODO: actually use this to set up a mysql facade.
	sourceDatabaseConnectionsMap map[string]map[string]any,
	flow flowcore.FlowNameType,
	flowType flowcore.FlowType,
) error {
	tfContext := tcflowContext.(*TrcFlowContext)

	// 	i. Init engine
	//     a. Get project, service, and table config template name.
	if flowType == TableSyncFlow {
		tfContext.ChangeFlowName = tfContext.FlowHeader.TableName() + "_Changes"
		// 3. Create a base seed template for use in vault seed process.
		var baseTableTemplate extract.TemplateResultData
		trcvutils.LoadBaseTemplate(tfmContext.DriverConfig, &baseTableTemplate, tfContext.GoMod, tfContext.FlowHeader.Source, tfContext.FlowHeader.ServiceName(), tfContext.FlowPath)
		tfContext.FlowData = &baseTableTemplate
	} else {
		// Use the flow name directly.
		tfContext.FlowHeader.Source = flow.FlowName()
	}

	for _, sDC := range sourceDatabaseConnectionsMap {
		if _, ok := sDC["dbingestinterval"]; ok {
			tfContext.RemoteDataSource["dbingestinterval"] = sDC["dbingestinterval"]
		} else {
			var d time.Duration = 60
			tfContext.RemoteDataSource["dbingestinterval"] = d
		}
		// if mysql.IsMysqlPullEnabled() || mysql.IsMysqlPushEnabled() { //Flag is now replaced by syncMode in controller
		// Create remote data source with only what is needed.
		if flow.FlowName() != flowcore.TierceronControllerFlow.TableName() {
			if region, ok := sDC["dbsourceregion"].(string); ok {
				tfContext.RemoteDataSource["region-"+region] = sDC
				if _, ok := sDC["dbsourceurl"].(string); ok {
					retryCount := 0
					tfmContext.LogInfo("Obtaining resource connections for : " + flow.TableName() + "-" + region)
				retryConnectionAccess:
					dbsourceConn, err := trcdbutil.OpenDirectConnection(tfmContext.DriverConfig, tfContext.GoMod, sDC["dbsourceurl"].(string), sDC["dbsourceuser"].(string), func() (string, error) { return url.QueryEscape(sDC["dbsourcepassword"].(string)), nil })
					if err != nil && err.Error() != "incorrect URL format" {
						if retryCount < 3 && dbsourceConn == nil {
							retryCount = retryCount + 1
							goto retryConnectionAccess
						}
					}

					if err != nil {
						tfmContext.Log("Couldn't get dedicated database connection.  Sync modes will fail for "+sDC["dbsourceregion"].(string)+".", err)
						tfmContext.Log("Couldn't get dedicated database connection: "+err.Error(), err)
					} else {
						defer dbsourceConn.Close()
					}
					tfmContext.LogInfo("Obtained resource connection for : " + flow.TableName() + "-" + region)
					tfContext.RemoteDataSource["region-"+region].(map[string]any)["connection"] = dbsourceConn
					tfContext.DataSourceRegions = append(tfContext.DataSourceRegions, region)

					if region == "west" { // Sets west as default connection for non-region controlled flows.
						tfContext.RemoteDataSource["connection"] = dbsourceConn
						tfContext.RemoteDataSource["dbsourceregion"] = region
					}
				}
			}
		}
	}

	if initConfigWG, ok := tfContext.RemoteDataSource["controllerInitWG"].(*sync.WaitGroup); ok {
		tfmContext.FlowControllerUpdateLock.Lock()
		if initConfigWG != nil {
			initConfigWG.Done()
		}
		tfmContext.FlowControllerUpdateLock.Unlock()
	}
	//
	//
	// Hand processing off to process flow implementor.
	//
	flowError := processFlowController(tfmContext, tfContext)
	if flowError != nil {
		tfmContext.Log(flowError.Error(), flowError)
	}

	return nil
}

func (tfmContext *TrcFlowMachineContext) SetPermissionUpdate(tcFlowContext flowcore.FlowContext) {
	tfContext := tcFlowContext.(*TrcFlowContext)
	if tfmContext.PermissionChan != nil {
		tfmContext.PermissionChan <- PermissionUpdate{tfContext.FlowHeader.TableName(), tfContext.GetFlowStateState()}
	}
}

func (tfmContext *TrcFlowMachineContext) PathToTableRowHelper(tcflowContext flowcore.FlowContext) ([]any, error) {
	tfContext := tcflowContext.(*TrcFlowContext)
	dataMap, readErr := tfContext.GoMod.ReadData(tfContext.GoMod.SectionPath)
	if readErr != nil || len(dataMap) == 0 {
		return nil, readErr
	}
	if tfContext.Inserter == nil {
		// Writes accumlated rows to the table.
		tableSQL, tableOk, _ := tfmContext.TierceronEngine.Database.GetTableInsensitive(nil, tfContext.FlowHeader.TableName())
		if tableOk {
			tfContext.Inserter = tableSQL.(*sqlememory.Table).Inserter(tfmContext.TierceronEngine.Context)
		} else {
			insertErr := errors.New("Unable to insert rows into:" + tfContext.FlowHeader.TableName())
			eUtils.LogErrorObject(tfmContext.DriverConfig.CoreConfig, insertErr, false)
			return nil, insertErr
		}

	}

	rowDataMap := make(map[string]string, 1)
	for columnName, columnData := range dataMap {
		if dataString, ok := columnData.(string); ok {
			rowDataMap[columnName] = dataString
		} else {
			if columnData != nil { // Cover non strings if possible.
				rowDataMap[columnName] = fmt.Sprintf("%v", columnData)
				continue
			}
			return nil, errors.New("Found data that was not a string - unable to write columnName: " + columnName + " to " + tfContext.FlowHeader.TableName())
		}
	}
	if tfmContext.ShouldLoadRow != nil {
		load, err := tfmContext.ShouldLoadRow(tfmContext, tfContext, rowDataMap)
		if err != nil {
			return nil, err
		}
		if !load {
			return nil, &SkipRowError{Reason: "row excluded by flow startup filter"}
		}
	}
	row, err := tfmContext.writeToTableHelper(tfContext, nil, rowDataMap)
	if err != nil {
		return nil, err
	}

	if region, exists := rowDataMap["region"]; exists {
		if kernelopts.BuildOptions.IsKernel() && !kernelopts.BuildOptions.IsKernelZ() && !eUtils.IsRegionSupported(tfmContext.DriverConfig, region) {
			return nil, &SkipRowError{
				Reason: fmt.Sprintf("Region mismatch: %s (row) vs %v (current)",
					region, tfmContext.DriverConfig.CoreConfig.Regions),
			}
		}
	}

	if row != nil {
		if err := tfContext.Inserter.Insert(tfmContext.TierceronEngine.Context, row); err != nil {
			if !strings.Contains(err.Error(), "duplicate primary key") && !strings.Contains(err.Error(), "invalid type") {
				eUtils.LogErrorObject(tfmContext.DriverConfig.CoreConfig, err, false)
			}
		}
		return nil, nil
	}
	return nil, nil
}

func (tfmContext *TrcFlowMachineContext) DeliverTheStatistic(
	tcflowContext flowcore.FlowContext,
	dfs *tccore.TTDINode,
	id string,
	indexPath string,
	idName string,
	vaultWriteBack bool,
) {
	tfContext := tcflowContext.(*TrcFlowContext)
	DeliverStatistic(tfmContext, tfContext, tfContext.GoMod, dfs, id, indexPath, idName, tfContext.Logger, vaultWriteBack)
}

func (tfmContext *TrcFlowMachineContext) LoadBaseTemplate(
	tcflowContext flowcore.FlowContext,
) (flowcore.TemplateData, error) {
	tfContext := tcflowContext.(*TrcFlowContext)
	var baseTableTemplate extract.TemplateResultData
	loadTemplateError := trcvutils.LoadBaseTemplate(tfmContext.DriverConfig, &baseTableTemplate, tfContext.GoMod, tfContext.FlowHeader.Source, tfContext.FlowHeader.ServiceName(), tfContext.FlowPath)
	return &baseTableTemplate, loadTemplateError
}

func (tfmContext *TrcFlowMachineContext) writeToTableHelper(tfContext *TrcFlowContext, valueColumns map[string]string, secretColumns map[string]string) ([]any, error) {
	tableSQL, tableOk, _ := tfmContext.TierceronEngine.Database.GetTableInsensitive(nil, tfContext.FlowHeader.TableName())
	var table *sqlememory.Table

	// TODO: Do we want back lookup by sociiId on all rows?
	// if sociiId, ok := secretColumns["sociiId"]; ok {
	// 	valueColumns["sociiId"] = sociiId
	// }
	// valueColumns["_Version_"] = version

	if !tableOk {
		// This is cacheable...
		tableSchema := sqle.NewPrimaryKeySchema([]*sqle.Column{})

		columnKeys := []string{}

		for valueKeyColumn := range valueColumns {
			columnKeys = append(columnKeys, valueKeyColumn)
		}

		for secretKeyColumn := range secretColumns {
			columnKeys = append(columnKeys, secretKeyColumn)
		}

		// Alpha sort -- yay...?
		sort.Strings(columnKeys)

		for _, columnKey := range columnKeys {
			column := sqle.Column{Name: columnKey, Type: sqle.Text, Source: tfContext.FlowHeader.TableName()}
			tableSchema.Schema = append(tableSchema.Schema, &column)
		}

		table = sqlememory.NewTable(tfContext.FlowHeader.TableName(), tableSchema, nil)
		m.Lock()
		tfmContext.TierceronEngine.Database.AddTable(tfContext.FlowHeader.TableName(), table)
		m.Unlock()
	} else {
		table = tableSQL.(*sqlememory.Table)
	}

	row := []any{}

	// TODO: Add Enterprise, Environment, and Version....
	allDefaults := true
	for _, column := range table.Schema() {
		if value, ok := valueColumns[column.Name]; ok {
			var iVar any
			var cErr error
			if value == "<Enter Secret Here>" || value == "" || value == "0" {
				iVar, cErr = column.Type.Convert("")
				if cErr != nil {
					iVar = nil
				}
			} else {
				cloned, err := stringClone(value)
				if err != nil {
					return nil, err
				}
				iVar, _ = column.Type.Convert(cloned)
				allDefaults = false
			}
			row = append(row, iVar)
		} else if secretValue, svOk := secretColumns[column.Name]; svOk {
			var iVar any
			var cErr error
			if tcopts.BuildOptions.CheckIncomingColumnName(column.Name) && secretValue != "<Enter Secret Here>" && secretValue != "" {
				flowSource := tfContext.FlowHeader.SourceAlias
				if flowSource == "" {
					flowSource = tfContext.FlowHeader.Source
				}
				decodedValue, secretValue, lmQuery, lm, incomingValErr := tcopts.BuildOptions.CheckFlowDataIncoming(secretColumns, secretValue, flowSource, tfContext.FlowHeader.TableName())
				if incomingValErr != nil {
					tfmContext.Log("error checking incoming data flow", incomingValErr)
					continue
				}
				if lmQuery != "" {
					rows, _ := tfmContext.CallDBQuery(tfContext, map[string]any{"TrcQuery": lmQuery}, nil, true, "SELECT", nil, "") // Query to alert change channel
					if len(rows) > 0 {
						if WhichLastModified(rows[0][0], lm) { // True if table is more recent
							continue
						}
					}
				}
				if secretValue == "" {
					iVar = []uint8(decodedValue)
				} else {
					cloned, err := stringClone(secretValue)
					if err != nil {
						return nil, err
					}
					iVar, _ = column.Type.Convert(cloned)
				}
				allDefaults = false
			} else if secretValue == "<Enter Secret Here>" || secretValue == "" {
				iVar, cErr = column.Type.Convert("")
				if cErr != nil {
					iVar = nil
				}
			} else {
				cloned, err := stringClone(secretValue)
				if err != nil {
					return nil, err
				}
				iVar, _ = column.Type.Convert(cloned)
				allDefaults = false
			}
			row = append(row, iVar)
		} else if _, svOk := secretColumns[column.Name]; !svOk {
			var iVar any
			if tcopts.BuildOptions.CheckIncomingAliasColumnName(column.Name) { // Specific case for controller
				iVar, _ = column.Type.Convert(row[0].(string))
			} else {
				iVar, _ = column.Type.Convert(column.Default.String())
			}
			row = append(row, iVar)
			//
		}
	}

	if !allDefaults {
		return row, nil
	}
	return nil, nil
}

func (tfmContext *TrcFlowMachineContext) Log(msg string, err error) {
	if err != nil {
		eUtils.LogMessageErrorObject(tfmContext.DriverConfig.CoreConfig, msg, err, false)
	} else {
		eUtils.LogInfo(tfmContext.DriverConfig.CoreConfig, msg)
	}
}

func (tfmContext *TrcFlowMachineContext) LogInfo(msg string) {
	eUtils.LogInfo(tfmContext.DriverConfig.CoreConfig, msg)
}

func (tfmContext *TrcFlowMachineContext) rawTrcdbModeEnabled() bool {
	return tfmContext != nil && tfmContext.RawTrcdbMode
}

func (tfmContext *TrcFlowMachineContext) GetLogger() *log.Logger {
	if tfmContext.DriverConfig != nil {
		return tfmContext.DriverConfig.CoreConfig.Log
	}
	return nil
}

func (tfmContext *TrcFlowMachineContext) WaitAllFlowsLoaded() {
	tfmContext.FlowMapLock.RLock()
	flows := make([]*TrcFlowContext, 0, len(tfmContext.FlowMap))
	for _, flow := range tfmContext.FlowMap {
		flows = append(flows, flow)
	}
	tfmContext.FlowMapLock.RUnlock()
	for _, flow := range flows {
		initializing := flow.IsInit() && !flow.IsPreloaded()
		if initializing {
			tfmContext.DriverConfig.CoreConfig.Log.Printf("Waiting for flow to unlock: %s\n", flow.FlowHeader.FlowName())
		}
		flow.WaitFlowLoaded()
		if initializing {
			tfmContext.DriverConfig.CoreConfig.Log.Printf("Flow unlocked: %s\n", flow.FlowHeader.FlowName())
		}
	}
}

func (tfmContext *TrcFlowMachineContext) GetDfsChan() *chan *tccore.TTDINode {
	return tfmContext.DfsChan
}

func (tfmContext *TrcFlowMachineContext) GetFlows() []flowcore.FlowContext {
	tfmContext.FlowMapLock.RLock()
	flows := make([]flowcore.FlowContext, 0, len(tfmContext.FlowMap))
	for _, flow := range tfmContext.FlowMap {
		flows = append(flows, flow)
	}
	tfmContext.FlowMapLock.RUnlock()
	return flows
}

func (tfmContext *TrcFlowMachineContext) GetFlowChatMsgSenderChan() *chan *tccore.ChatMsg {
	return tfmContext.FlowChatMsgSenderChan
}
