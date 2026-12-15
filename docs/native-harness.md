# Native harness routing

Some providers suspend accounts that are used from any client other than their
own. Native harness routing ties each listed provider to the inbound API format
of its own client:

```yaml
routing:
  native-harness:
    claude: [claude]          # Claude Code, /v1/messages
    antigravity: [gemini]     # Antigravity CLI, /v1beta/models/{model}:generateContent
    gemini-cli: [gemini]
```

The map is empty by default, and an empty map leaves routing unchanged. Keys
are provider names, and values are the inbound formats that may reach that
provider:

| Format | Endpoints |
| --- | --- |
| `claude` | `/v1/messages`, `/v1/messages/count_tokens` |
| `gemini` | `/v1beta/models/{model}:generateContent`, `:streamGenerateContent`, `:countTokens` |
| `openai` | `/v1/chat/completions`, `/v1/completions` |
| `openai-response` | `/v1/responses` (HTTP and WebSocket), `/backend-api/codex/responses` |
| `interactions` | `/v1beta/interactions` |

Unlisted providers stay unrestricted. A provider listed with `[]` refuses every
request.

## Enforcement

CPA applies the rule after it resolves the requested model to its providers and
before it selects a credential. Resolution covers OAuth model aliases, forked
aliases, prefixed names and thinking suffixes. CPA removes each listed provider
that does not accept the request's inbound format, so none of that provider's
credentials can be selected.

A model can be served by both a restricted provider and an unrestricted one,
such as a Gemini model from both Antigravity and a Gemini API key. In that case
a request in another format uses the unrestricted provider. When no provider
remains, CPA answers `403` without contacting an upstream. The error uses the
endpoint's error format: an OpenAI error with code `native_harness_required`,
a Claude `permission_error`, or a Gemini `PERMISSION_DENIED`. Its message names
the model, the provider and the client the request must come from:

```text
model "gemini-4-neon" is served by antigravity and may only be requested from the
Antigravity CLI through the Gemini API (/v1beta/models/{model}:generateContent);
this request used the OpenAI Responses API
```

Model lists only advertise models that the endpoint can use. `/v1/models`,
including the Codex catalog requested with `?client_version=`, uses the
`openai` and `openai-response` formats. The Claude-format `/v1/models` uses
`claude`, and `/v1beta/models` uses `gemini`.

## Enable on a running installation

Replace the section through the v8 management API. The change applies
immediately and is saved to the config file:

```bash
curl -X PUT "https://<host>/v8/management/config/routing/native-harness" \
  -H "Authorization: Bearer <management-key>" \
  -H "Content-Type: application/json" \
  -d '{"claude":["claude"],"antigravity":["gemini"],"gemini-cli":["gemini"]}'
```

Read it back with `GET` on the same path. Remove it with `DELETE` to turn the
feature off.

## Limits

The rule applies to requests that go through CPA's credential manager. It does
not cover plugin executors selected by a plugin model router, Home mode (the
cluster resolves credentials remotely) or the Codex Realtime and Live
endpoints, which serve Codex only. The inbound format identifies the API, not
the client program. A client that speaks the Claude Messages API can still use
a `claude`-restricted provider.
