package keyquota

import (
	"context"

	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func init() {
	coreusage.RegisterPlugin(usagePlugin{})
}

// usagePlugin feeds every upstream attempt's usage record into the default ledger.
type usagePlugin struct{}

func (usagePlugin) HandleUsage(_ context.Context, record coreusage.Record) {
	ledger := Default()
	tokens := record.Detail.TotalTokens
	if tokens == 0 {
		tokens = record.Detail.InputTokens + record.Detail.OutputTokens
	}
	readings := ParseReadings(record.Provider, record.ResponseHeaders, ledger.Now())
	ledger.Record(record.Provider, record.AuthID, record.APIKey, tokens, readings)
}
