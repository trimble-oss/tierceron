package core

import (
	"fmt"
	"strings"

	sqle "github.com/dolthub/go-mysql-server/sql"
	sqlee "github.com/dolthub/go-mysql-server/sql/expression"
	flowcore "github.com/trimble-oss/tierceron-core/v2/flow"
	trcdb "github.com/trimble-oss/tierceron/atrium/trcdb"
)

func (tfmContext *TrcFlowMachineContext) SeedVaultIndex(context flowcore.FlowContext, index string) error {
	tfContext, ok := context.(*TrcFlowContext)
	if !ok || tfContext.GoMod == nil || !tfContext.ReadOnly || tfmContext.TrcdbMode != "sparse" {
		return fmt.Errorf("sparse Vault index seeding is unavailable")
	}
	return tfmContext.seedVaultIndex(tfContext, index, func(path string) ([]string, error) {
		secret, err := tfContext.GoMod.List(path, tfmContext.DriverConfig.CoreConfig.Log)
		if err != nil {
			return nil, fmt.Errorf("list Vault index: %w", err)
		}
		if secret == nil {
			return nil, fmt.Errorf("Vault index %s is unavailable", path)
		}
		keys, ok := secret.Data["keys"].([]any)
		if !ok {
			return nil, fmt.Errorf("Vault index %s returned invalid keys", path)
		}
		values := make([]string, 0, len(keys))
		for _, key := range keys {
			value, ok := key.(string)
			if !ok || strings.TrimSuffix(value, "/") == "" {
				return nil, fmt.Errorf("Vault index %s returned an invalid key", path)
			}
			values = append(values, strings.TrimSuffix(value, "/"))
		}
		return values, nil
	})
}

func (tfmContext *TrcFlowMachineContext) seedVaultIndex(tfContext *TrcFlowContext, index string, list func(string) ([]string, error)) error {
	if index == "" || tfContext.FlowHeader == nil || tfContext.FlowHeader.Source == "" || tfContext.FlowHeader.SourceAlias == "" {
		return fmt.Errorf("invalid sparse Vault index configuration")
	}
	path := "super-secrets/Index/" + tfContext.FlowHeader.Source + "/" + index
	values, err := list(path)
	if err != nil {
		return err
	}
	quote := func(value string) string { return "`" + strings.ReplaceAll(value, "`", "``") + "`" }
	statement := fmt.Sprintf("INSERT IGNORE INTO %s.%s (%s) VALUES (:value)",
		quote(tfContext.FlowHeader.SourceAlias), quote(tfContext.FlowHeader.FlowName()), quote(index))
	for _, value := range values {
		if value == "" {
			return fmt.Errorf("Vault index %s returned an empty key", path)
		}
		bindings := map[string]sqle.Expression{"value": sqlee.NewLiteral(value, sqle.Text)}
		result, _, _, err := trcdb.QueryWithBindings(tfmContext.TierceronEngine, statement, bindings, tfContext.QueryLock)
		if err != nil {
			return fmt.Errorf("insert sparse index value into %s: %w", tfContext.FlowHeader.FlowName(), err)
		}
		if result != "ok" {
			return fmt.Errorf("insert sparse index value into %s failed", tfContext.FlowHeader.FlowName())
		}
	}
	return nil
}
