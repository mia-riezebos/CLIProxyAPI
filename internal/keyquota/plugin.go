package keyquota

import (
	"context"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func init() {
	coreusage.RegisterPlugin(usagePlugin{})
}

// usagePlugin counts every upstream attempt's tokens against its key, account and pool.
type usagePlugin struct{}

func (usagePlugin) HandleUsage(_ context.Context, record coreusage.Record) {
	tokens := record.Detail.TotalTokens
	if tokens == 0 {
		tokens = record.Detail.InputTokens + record.Detail.OutputTokens
	}
	Default().AddTokens(PoolFor(record.Provider, record.Model), record.AuthID, record.APIKey, tokens)
}
