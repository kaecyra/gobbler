# ADR-00065: An OpenAI-compatible LLM provider, over plain HTTP, for self-hosted models

**Status:** Accepted

**Date:** 2026-12-30

## Context

The owner runs models of their own on the home network, behind a LiteLLM
gateway that speaks the OpenAI chat completions API and gives each app its own
bearer key. They want gobbler to use them: the more work that stays on local
models, the better. [ADR-00007](00007-llm-provider-interface.md) keeps
providers interchangeable behind one interface and
[ADR-00056](00056-llm-provider-per-task.md) lets each task, text and vision,
name its own, so a third provider needs no change to ingestion or to the
router's contract. What it needs decided is how the provider talks to the
server, where its settings live, and what the page offers.

Options considered for how it talks to the server:

- **The official `openai-go` SDK.** Rejected. The surface used is one POST and
  one GET. The SDK is a large dependency, moves with OpenAI's own API, and its
  types model features a gateway may not implement, so the code it saves is
  small and the version it pins is a risk. Claude and Gemini use their SDKs
  because their wire formats are not a standard; this one is.
- **Plain `net/http` with JSON structs.** Chosen.

Options considered for how the answer is constrained to the schema:

- **Tool calling**, as the Claude provider does. Rejected: support for tools
  varies across the servers and models behind a gateway.
- **`response_format` of type `json_schema`, strict.** Chosen. It is what the
  gateway documents for constrained decoding, and the Gemini provider already
  works this way, so the answer is JSON text decoded by the same strict
  decoder.
- **A prompt that asks for JSON.** Rejected: nothing then constrains the model.

## Decision

`openai` is a third provider name. A task that names it is answered by a
provider in `internal/llm/openai`, implementing `ingest.Provider` (structure,
and transcribe a photo) and `complete.Classifier` as the other two do, over
`POST {base URL}/chat/completions`.

- **Requests.** A photo is an `image_url` part carrying a `data:` URL, ahead of
  the text. Structuring and classifying set a strict `json_schema` response
  format built from the same schemas the other providers send; a transcription
  sets none, so the model cannot structure the page
  ([ADR-00053](00053-photo-vision-transcription.md)). The output limit and the
  call timeout are the ones the other providers use. A response that was cut
  off, declined, empty, or does not match the schema is an error and never a
  partial draft ([ADR-00006](00006-rule-first-ingestion.md)).
- **Settings.** The base URL is a plain LLM setting, `openai_base_url`, and the
  key is an integration secret, `openai_key`, stored as
  [ADR-00057](00057-integration-settings-in-the-database.md) stores the other
  keys. Both are entered on the Deployment page. No environment variable is
  added. A task naming `openai` with no base URL or no key is off, the same as a
  task with no key for another provider. A saved base URL that is not an
  `http` or `https` URL without credentials, query or fragment is refused at
  save and is a fault at load.
- **Models.** The model is chosen from the server's `GET {base URL}/models`
  listing with the saved key, as for the other providers
  ([ADR-00056](00056-llm-provider-per-task.md)). The listing reports no
  capabilities, so text and vision list alike and a model that cannot read
  images fails when it is called.
- **Secrets and content.** The key is sent in an `Authorization` header only,
  never in a URL or on a command line, and is removed from any error stored or
  shown. A prompt, an image or an answer is never logged, and an error keeps the
  server's own message, cut short, never its raw body, which a gateway may fill
  with the prompt.
- **Cost.** Calls are recorded as for the other providers
  ([ADR-00058](00058-llm-usage-and-cost.md)). OpenRouter prices no model of a
  self-hosted server, so its calls are unpriced until the operator sets a price,
  and the usage page counts them as unpriced, not as free.

## Consequences

This amends ADR-00007, which named two providers and said each used its
official SDK, and ADR-00056, whose providers are `claude` and `gemini`.

The key travels in clear text when the base URL is `http`, as a gateway on the
home network is. The operator who enters one accepts that; it is not a reason
to forbid `http` on a private network.

**Obligations:**

1. ADR-00007 and ADR-00056 each gain a note at the passage they amend, and
   `docs/adr/README.md` carries this record's row and the two "Amended by"
   entries.
2. `internal/llm/openai` passes the shared contract suites in `llmtest` for
   structure, transcribe and classify, over an `httptest` server, and has tests
   for the request shape of text and image, the schema, an error response, and
   a response with no key in any log.
3. A router test shows a task naming `openai` reaches the server with the saved
   key, and that a missing base URL or key leaves the task off with
   `ingest.ErrNoProvider`.
4. `docs/operations.md`'s LLM section describes the provider, its base URL and
   the unpriced calls, and `docs/design.md`'s package table lists
   `llm/openai`.
