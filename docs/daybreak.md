# Daybreak

Daybreak is OpenAI's access program for cybersecurity work (`daybreak_blue`,
`daybreak_red`). An enrolled ChatGPT account may select it per turn; every
other account gets the `standard` program. Codex can use Daybreak through CPA
when at least one Codex account in CPA is enrolled.

## What CPA does

- **Learns availability per account.** Every `quota-poll-interval` (default
  300 seconds), CPA fetches each Codex account's own catalog,
  `GET https://chatgpt.com/backend-api/codex/models`, which is where Codex
  itself reads Daybreak availability for a ChatGPT login. It keeps each
  model's `available_access_programs` per account. A failed poll keeps the
  last result. API-key Codex credentials are not polled.
- **Advertises it in the Codex catalog.** `GET /v1/models?client_version=…`
  gives each Codex model the programs its accounts report: a program is listed
  when any account offers it, and `daybreak_availability` is `available` when
  any account has Daybreak. Models no Codex account reports, including models
  served by other providers, list no access programs, so Codex sends none for
  them.
- **Forwards the selection.** The request's `access_programs` and the
  response's `access_programs` (the program the backend applied) pass through
  unchanged on `/v1/responses`, `/backend-api/codex/responses`, and their
  WebSocket transports.
- **Routes to enrolled accounts only.** A request whose
  `access_programs.cyber` is anything but `standard` goes only to Codex
  accounts that offer that program for the model. With none, CPA answers
  like the backend does for an account that is not enrolled:
  `403 access_program_not_enabled`. Standard requests route as before.

Daybreak is a Codex feature, and CPA offers it only to Codex itself, identified
by its User-Agent: the Codex CLI (`codex_cli_rs`, `codex-tui`, `codex_exec`).
Other clients see only `standard` in the catalog,
and a Daybreak request from them gets `403 daybreak_requires_codex`. The check
trusts the User-Agent, as native-harness routing trusts the API format: it keeps
Daybreak inside Codex, but a client that fakes Codex's User-Agent gets through.
Key policies decide who may use Daybreak at all.

A [key policy](key-policies.md) decides whether a client key may use Daybreak.
With `daybreak: false`, or no `daybreak` field, the key's catalog lists only
`standard` and a Daybreak request gets `403 daybreak_not_allowed`. Keys without
a policy may use Daybreak.

## Codex configuration

Codex sends access programs only to providers that declare support for them,
and a custom provider such as `cpa` does not by default. Add the capability to
the provider entry in `~/.codex/config.toml`:

```toml
model_provider = "cpa"

[model_providers.cpa]
name = "CPA"
base_url = "https://<host>/v1"
wire_api = "responses"
env_key = "CPA_API_KEY"
model_catalog_url = "https://<host>/v1/models"

[model_providers.cpa.capabilities]
cyber_access_programs = true
```

Codex then offers `/daybreak` when it is also signed in (ChatGPT or API key)
or the provider authenticates with an `auth` command instead of `env_key`.
The `cli_daybreak` and `api_key_cyber_access_programs` features must stay on;
both are on by default. Without the capability, Codex drops the selection
before sending the request.

To check the setup, run `/daybreak` in Codex with a model whose catalog entry
lists `daybreak_blue`, send a turn, and confirm the turn reports Daybreak as
its effective program.

## Limits

Daybreak routing covers requests that go through CPA's credential manager. It
does not cover Home mode, plugin executors chosen by a plugin model router, or
the Codex Realtime and Live endpoints. A WebSocket session pinned to an
account that is not enrolled fails a later Daybreak turn instead of moving to
an enrolled account. Availability lags the backend by up to one poll interval.
