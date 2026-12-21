# Key policies

A key policy limits one client API key. It can restrict the key to some
models and some upstream providers, and cap the key's share of the Claude
and Codex subscription pools. Keys without a policy behave as if the feature
did not exist.

```yaml
access:
  api-keys: [sk-friend-f3a9, sk-mia-0001]
  key-policies:
    - key: sk-friend-f3a9     # must match an entry in api-keys
      name: spacedouut        # label shown in the panel and in refusals
      providers: [codex]      # upstream providers; absent or empty allows all
      models: ["gpt-6.2-*"]   # glob patterns; absent or empty allows all
      quota:                  # max share of the pooled subscription, in percent
        codex: { 5h: 50, weekly: 20 }
```

- `models` uses Go `path.Match` globs (`*`, `?`, `[a-z]`) and ignores case.
  It matches the model name the client sent, before aliases are resolved.
  `*` does not match `/`.
- `providers` takes CPA's provider names: `aistudio`, `antigravity`,
  `claude`, `codex`, `devin`, `gemini`, `gemini-cli`, `gemini-interactions`,
  `kimi`, `kimi-ai`, `meta`, `vertex`, `xai`, and the name of each
  `openai-compatibility` entry (or `openai-compatible-<name>`).
- `quota` takes `claude` and `codex`, each with `5h` and `weekly` caps from
  0 to 100. Claude's 7-day window is `weekly`. A missing window is uncapped;
  `0` blocks the provider for that key.

## Routing

CPA checks the policy after it resolves the requested model to its providers
and before it selects a credential, in this order:

1. A model outside `models` gets `403 model_not_allowed`.
2. Providers outside `providers` are dropped. When none remain the request
   gets `403 provider_not_allowed`.
3. [Native harness routing](native-harness.md) applies unchanged.
4. Providers whose pool the key has used up to a cap are dropped. When none
   remain the request gets `429 key_quota_exceeded`, with `Retry-After` set
   to the seconds until the first of those windows resets.

A model served by a capped provider and another provider falls back to the
other one. Requests already in flight finish, so a key can overshoot its cap
slightly.

Refusals use the endpoint's error format, like native harness refusals: an
OpenAI error whose `code` is the refusal code, a Claude `permission_error` or
`rate_limit_error`, or a Gemini `PERMISSION_DENIED` or `RESOURCE_EXHAUSTED`.
The message names the key by its `name`.

Model lists (`/v1/models`, the Codex catalog, the Claude-format list and
`/v1beta/models`) show a key with a policy only the models it may request:
those matching `models` and served by an allowed provider.

## Quota attribution

Every Claude and Codex response reports the account's 5h and weekly
utilization: Claude in `Anthropic-Ratelimit-Unified-{5h,7d}-Utilization`
and `-Reset`, Codex in `X-Codex-{Primary,Secondary}-Used-Percent` with
`-Window-Minutes` and `-Reset-At` or `-Reset-After-Seconds`. CPA turns that
into a key's share:

- Per account and window, CPA counts the tokens each key sends. When the
  reported utilization rises from `u0` to `u1`, it splits `u1 − u0` across
  keys in proportion to their tokens, then starts counting again. Providers
  report whole percents, so tokens keep counting until the next visible
  rise.
- A rise with no CPA tokens behind it, such as use outside CPA, counts
  towards the pool but not towards any key.
- A key's consumption of a provider window is the sum of its points across
  that provider's accounts, divided by the number of accounts with a current
  reading. A 20% cap therefore means 20% of the pool.
- When an account's window passes its reported reset, or a reading moves the
  reset later, that account's points are dropped.

The ledger is saved to `key-quota.json` in the data directory, beside the
auth directory (`/data/key-quota.json` when `auth-dir` is `/data/auths`), and
survives restarts.

Antigravity cannot be capped: its responses carry no utilization signal, and
CPA does not poll a quota endpoint for it.

## Management API

Edit the policies through the generic v8 config handler. Writes are
validated, applied immediately and saved to the config file:

```bash
curl -X PUT "https://<host>/v8/management/config/access/key-policies" \
  -H "Authorization: Bearer <management-key>" \
  -H "Content-Type: application/json" \
  -d '[{"key":"sk-friend-f3a9","name":"spacedouut","providers":["codex"],"models":["gpt-6.2-*"],"quota":{"codex":{"5h":50,"weekly":20}}}]'
```

`GET` on the same path reads the list and `DELETE` removes it. A write
answers `400` when a key is missing from `access.api-keys` or has two
policies, a provider is unknown, a glob is malformed, a quota names a
provider other than `claude` or `codex` or a window other than `5h` or
`weekly`, or a cap is outside 0–100.

`GET /v8/management/key-quota` reports each provider's pool and each key's
share. `accounts` counts the accounts with a current reading. `cap` is
`null` for an uncapped window, and keys without a policy are named by their
masked key. Usage lists every provider with a current reading, plus any the
key has caps for:

```json
{
  "providers": {
    "antigravity": { "cappable": false, "reason": "no utilization signal" },
    "claude": {
      "cappable": true,
      "accounts": 0,
      "windows": {
        "5h": { "pool_utilization": 0, "resets_at": null },
        "weekly": { "pool_utilization": 0, "resets_at": null }
      }
    },
    "codex": {
      "cappable": true,
      "accounts": 2,
      "windows": {
        "5h": { "pool_utilization": 41.5, "resets_at": "2026-12-22T03:00:00Z" },
        "weekly": { "pool_utilization": 63, "resets_at": "2026-12-27T00:00:00Z" }
      }
    }
  },
  "keys": [
    {
      "name": "spacedouut",
      "key_masked": "sk-…f3a9",
      "has_policy": true,
      "usage": {
        "codex": {
          "5h": { "consumed": 3.2, "cap": 50, "resets_at": "2026-12-22T03:00:00Z" },
          "weekly": { "consumed": 4, "cap": 20, "resets_at": "2026-12-27T00:00:00Z" }
        }
      }
    },
    {
      "name": "sk-…0001",
      "key_masked": "sk-…0001",
      "has_policy": false,
      "usage": {
        "codex": {
          "5h": { "consumed": 0.8, "cap": null, "resets_at": "2026-12-22T03:00:00Z" },
          "weekly": { "consumed": 1, "cap": null, "resets_at": "2026-12-27T00:00:00Z" }
        }
      }
    }
  ]
}
```

## Limits

Policies apply to requests that go through CPA's credential manager, like
native harness routing. They do not cover plugin executors selected by a
plugin model router, Home mode, or the Codex Realtime and Live endpoints.
Plugin providers cannot be named in `providers`.
