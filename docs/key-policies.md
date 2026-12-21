# Key policies

A key policy limits one client API key. It can restrict the key to some
models and some upstream providers, and cap the key's share of a pooled
subscription quota. Keys without a policy behave as if the feature did not
exist.

```yaml
access:
  api-keys: [sk-friend-f3a9, sk-mia-0001]
  key-policies:
    - key: sk-friend-f3a9     # must match an entry in api-keys
      name: spacedouut        # label shown in the panel and in refusals
      providers: [codex, antigravity]  # absent or empty allows all
      models: ["gpt-6.2-*", "gemini-*"] # glob patterns; absent or empty allows all
      daybreak: true          # may select Daybreak on Codex models; default false
      quota:                  # max share of each pool, in percent
        codex: { 5h: 50, weekly: 20 }
        antigravity/gemini: { weekly: 30 }
        devin: { daily: 50 }
  quota-poll-interval: 300    # seconds between usage polls; default 300
```

- `models` uses Go `path.Match` globs (`*`, `?`, `[a-z]`) and ignores case.
  It matches the model name the client sent, before aliases are resolved.
  `*` does not match `/`.
- `providers` takes CPA's provider names: `aistudio`, `antigravity`,
  `claude`, `codex`, `devin`, `gemini`, `gemini-cli`, `gemini-interactions`,
  `kimi`, `kimi-ai`, `meta`, `vertex`, `xai`, and the name of each
  `openai-compatibility` entry (or `openai-compatible-<name>`).
- `daybreak` lets the key select OpenAI's [Daybreak](daybreak.md) access
  programs. A policy without it allows only the `standard` program. It needs
  `codex` among the allowed providers.
- `quota` is keyed by pool, and each pool takes `5h`, `daily` and `weekly`
  caps from 0 to 100. A missing window is uncapped; `0` blocks the pool for
  that key.

## Pools

A pool is a provider, or `provider/group` when the provider meters model
groups separately. These pools can be capped:

| Pool | Models | Windows the provider reports |
| --- | --- | --- |
| `claude` | all | `5h`, `weekly` (Claude's 7-day window) |
| `codex` | all | `5h`, `weekly` |
| `antigravity/gemini` | models whose name starts with `gemini` | as reported per bucket |
| `antigravity/claude-gpt` | every other Antigravity model | as reported per bucket |
| `devin` | all | `daily`, `weekly` |

Copilot, Kimi, Meta, Google Ultra and xAI cannot be capped yet. Copilot
reports a monthly allowance, and CPA does not poll the others.
`GET /v8/management/key-quota` lists them with `cappable: false` and a
reason.

## Routing

CPA checks the policy after it resolves the requested model to its providers
and before it selects a credential, in this order:

1. A model outside `models` gets `403 model_not_allowed`.
2. Providers outside `providers` are dropped. When none remain the request
   gets `403 provider_not_allowed`.
3. [Native harness routing](native-harness.md) applies unchanged.
4. A provider is dropped when the key is at or over a cap on the pool the
   model belongs to. When none remain the request gets
   `429 key_quota_exceeded`, with `Retry-After` set to the seconds until the
   first of those windows resets.
5. A request that selects Daybreak gets `403 daybreak_not_allowed` unless the
   policy sets `daybreak: true`, then goes only to enrolled Codex accounts
   (see [Daybreak](daybreak.md)).

A model served by a capped provider and another provider falls back to the
other one. The check reads only memory.

Refusals use the endpoint's error format, like native harness refusals: an
OpenAI error whose `code` is the refusal code, a Claude `permission_error` or
`rate_limit_error`, or a Gemini `PERMISSION_DENIED` or `RESOURCE_EXHAUSTED`.
The message names the key by its `name`.

Model lists (`/v1/models`, the Codex catalog, the Claude-format list and
`/v1beta/models`) show a key with a policy only the models it may request:
those matching `models` and served by an allowed provider. Without
`daybreak: true`, the Codex catalog lists only the `standard` program.

## Quota attribution

CPA polls every account of a cappable pool once per `quota-poll-interval`,
even before any cap is set, using the endpoints the management panel reads:
Claude `api/oauth/usage`, Codex `backend-api/wham/usage`, Antigravity
`v1internal:retrieveUserQuotaSummary`, and Devin `GetUserStatus`.

- Each request adds its tokens to a counter for its key, account and pool.
  This happens in memory only.
- When a poll shows an account's window rising from `u0` to `u1`, CPA splits
  `u1 − u0` across keys in proportion to their counted tokens, then starts
  counting again. Providers report utilization in coarse steps, so when a
  poll shows no rise the tokens keep counting until the next one.
- A rise with no CPA tokens behind it, such as use outside CPA, counts
  towards the pool but not towards any key.
- A key's consumption of a pool window is the sum of its points across the
  pool's accounts, divided by the number of accounts with a current reading.
  A 20% cap therefore means 20% of the pool.
- When an account's window passes its reported reset, or a poll moves the
  reset later, that account's points are dropped.

Enforcement lags the provider by up to one poll interval, and requests in
flight finish, so a key can overshoot its cap by what it sends in that time.

After each poll CPA saves the ledger to `key-quota.json` in the data
directory, beside the auth directory (`/data/key-quota.json` when `auth-dir`
is `/data/auths`). A restart keeps consumption and counted tokens.

## Management API

Edit the policies through the generic v8 config handler. Writes are
validated, applied immediately and saved to the config file:

```bash
curl -X PUT "https://<host>/v8/management/config/access/key-policies" \
  -H "Authorization: Bearer <management-key>" \
  -H "Content-Type: application/json" \
  -d '[{"key":"sk-friend-f3a9","name":"spacedouut","providers":["codex"],"models":["gpt-6.2-*"],"quota":{"codex":{"5h":50,"weekly":20}}}]'
```

`GET` on the same path reads the list and `DELETE` removes it.
`access/quota-poll-interval` works the same way. A key-policies write
answers `400` when a key is missing from `access.api-keys` or has two
policies, a provider is unknown, `daybreak` is set without the `codex`
provider, a glob is malformed, a quota names a pool
that cannot be capped or a window other than `5h`, `daily` or `weekly`, or a
cap is outside 0–100.

`GET /v8/management/key-quota` reports each pool and each key's share of it.

- `pools` lists every cappable pool, plus each provider with credentials
  that cannot be capped. `accounts` counts the accounts with a current
  reading. `windows` lists the windows the pool's accounts have reported and
  is absent until the first poll.
- `keys` lists every entry in `access.api-keys`. Keys without a policy are
  named by their masked key. `usage` lists each pool with a current reading,
  plus any pool the key has caps for. `cap` is `null` for an uncapped window.

```json
{
  "pools": {
    "antigravity/claude-gpt": { "provider": "antigravity", "cappable": true, "accounts": 0 },
    "antigravity/gemini": {
      "provider": "antigravity",
      "cappable": true,
      "accounts": 1,
      "windows": { "weekly": { "pool_utilization": 20, "resets_at": "2026-12-27T00:00:00Z" } }
    },
    "claude": { "provider": "claude", "cappable": true, "accounts": 0 },
    "codex": {
      "provider": "codex",
      "cappable": true,
      "accounts": 2,
      "windows": {
        "5h": { "pool_utilization": 41.5, "resets_at": "2026-12-22T03:00:00Z" },
        "weekly": { "pool_utilization": 63, "resets_at": "2026-12-27T00:00:00Z" }
      }
    },
    "copilot": {
      "provider": "copilot",
      "cappable": false,
      "reason": "reports a monthly allowance, not a 5h, daily or weekly window"
    },
    "devin": {
      "provider": "devin",
      "cappable": true,
      "accounts": 1,
      "windows": { "daily": { "pool_utilization": 16, "resets_at": "2026-12-22T00:00:00Z" } }
    },
    "kimi": { "provider": "kimi", "cappable": false, "reason": "no usage endpoint polled for this provider" }
  },
  "keys": [
    {
      "name": "spacedouut",
      "key_masked": "sk-…f3a9",
      "has_policy": true,
      "usage": {
        "antigravity/gemini": { "weekly": { "consumed": 0, "cap": null, "resets_at": "2026-12-27T00:00:00Z" } },
        "codex": {
          "5h": { "consumed": 3.2, "cap": 50, "resets_at": "2026-12-22T03:00:00Z" },
          "weekly": { "consumed": 4, "cap": 20, "resets_at": "2026-12-27T00:00:00Z" }
        },
        "devin": { "daily": { "consumed": 6, "cap": 50, "resets_at": "2026-12-22T00:00:00Z" } }
      }
    },
    {
      "name": "sk-…0001",
      "key_masked": "sk-…0001",
      "has_policy": false,
      "usage": {
        "antigravity/gemini": { "weekly": { "consumed": 0, "cap": null, "resets_at": "2026-12-27T00:00:00Z" } },
        "codex": {
          "5h": { "consumed": 0.8, "cap": null, "resets_at": "2026-12-22T03:00:00Z" },
          "weekly": { "consumed": 1, "cap": null, "resets_at": "2026-12-27T00:00:00Z" }
        },
        "devin": { "daily": { "consumed": 0, "cap": null, "resets_at": "2026-12-22T00:00:00Z" } }
      }
    }
  ]
}
```

## Limits

Policies apply to requests that go through CPA's credential manager, like
native harness routing. They do not cover plugin executors selected by a
plugin model router, Home mode, or the Codex Realtime and Live endpoints.
Plugin providers cannot be named in `providers`. API-key credentials are not
polled; only subscription accounts carry a pooled quota.
The quota gate picks an Antigravity request's pool from the global
`oauth-model-alias` table, before an account is chosen. An account whose own
alias list maps the same name to a model in the other group is checked against
the wrong pool; usage is still recorded against the right one.
