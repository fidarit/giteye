# Giteye

[![CI](https://github.com/fidarit/giteye/actions/workflows/publish-image.yml/badge.svg)](https://github.com/fidarit/giteye/actions/workflows/publish-image.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Gitea 1.27+](https://img.shields.io/badge/Gitea-1.27.0%2B-609926)](https://github.com/go-gitea/gitea/releases/tag/v1.27.0)

Giteye is a self-hosted AI code reviewer for Gitea. It gives teams using Gitea a way to run reviews with their own OpenAI-compatible model endpoint and decide exactly when a review starts: request the Giteye bot as a reviewer on a pull request.

Unlike a one-shot diff commenter, Giteye keeps review findings connected to their inline discussion threads. It can respond to a developer's reply, re-check a finding on a later review, and resolve its own thread when the issue is fixed or withdrawn.

## Features

- **On-demand reviews for Gitea.** A reviewer request starts a review. Opening or updating a pull request does not trigger one by itself.
- **Review threads with follow-up.** Giteye posts native Gitea reviews and inline comments, answers replies in its own threads, and can resolve findings that no longer apply.
- **Large pull request support.** Oversized diffs are split into bounded segments. Findings are combined and checked against the current diff before posting.
- **Bring your own model.** Connect any provider that supports OpenAI-compatible Chat Completions. Choose the review language and add or replace review instructions.
- **Optional MCP tools.** Connect a Streamable HTTP MCP server to provide read-only tools to the model, with explicit opt-in for other tools.
- **Self-hosted and configurable.** Run with Docker Compose, configure repositories independently, and set a limit on concurrent reviews.

## How it works

1. Gitea sends a signed webhook when the bot is requested as a reviewer, or when someone replies to an active Giteye inline thread.
2. Giteye verifies the webhook signature, fetches the pull request context from Gitea, and sends the relevant diff and discussion to the configured model endpoint.
3. Giteye validates inline comment locations against the current diff, then posts a native review, replies in a thread, or resolves an eligible Giteye finding.

Review context includes the PR timeline in chronological order, including push events and their commit IDs, reviews, and inline discussions. Commit messages are included when they can be retrieved from the current PR; commits removed by a force push may appear by ID only.

Giteye does not clone repositories or store reviews in a database. See [Data flow and storage](#data-flow-and-storage), [Security and privacy](#security-and-privacy), and [SECURITY.md](SECURITY.md) for operational security details and vulnerability reporting.

## Requirements

- Gitea **1.27.0 or newer**. Giteye uses the review-comment reply API introduced in that release.
- A reachable Gitea server and a dedicated bot account with access to the repositories it will review.
- An OpenAI-compatible Chat Completions endpoint, API key, and model name.
- Docker Compose. Building from source requires Go **1.27**.

## Quick start

### 1. Create a Gitea bot

Create a dedicated account, for example `giteye`, and grant it access to the repositories it should review. For a classic Gitea access token, Giteye uses these scopes:

- `read:repository` and `write:repository` to read pull requests and post reviews and inline comments.
- `read:issue` and `write:issue` to read discussion and reply to comments.

Create a token for the bot and keep it private.

### 2. Configure Giteye

Clone the repository, then create the local environment and configuration files:

```sh
cp .env.example .env
cp config.example.yaml config.yaml
```

Edit `.env` and set `GITEA_URL`, `GITEA_TOKEN`, `GITEA_BOT_USERNAME`, `WEBHOOK_SECRET`, `AI_BASE_URL`, `AI_API_KEY`, and `AI_MODEL`. Use a long random webhook secret, for example `openssl rand -hex 32`. Keep `.env` and `config.yaml` out of source control.

The included Compose file mounts `config.yaml` at `/app/config.yaml`. Environment variables in `.env` override matching YAML settings. To configure everything through environment variables, remove that volume entry from `compose.yaml`.

Start the service and check its logs:

```sh
docker compose up -d
docker compose logs -f giteye
```

Giteye listens on port `8080` by default. `GET /healthz` is the liveness endpoint.

### 3. Add the Gitea webhook

In repository settings, open **Webhooks** and add a Gitea webhook with:

- Target URL: `https://<your-host>/webhook`
- HTTP method: `POST`
- Content type: `application/json`
- Secret: the same value as `WEBHOOK_SECRET`
- Events: **Pull Request Review Request** and **Pull Request Comments**

Use a reachable HTTPS URL and allow Gitea to connect to it. An organization or system webhook can cover multiple repositories.

### 4. Request the first review

Open a pull request and request the `giteye` account as a reviewer. Giteye starts a review only when it receives the `review_requested` action for that bot. A new commit or pull request update alone does not start another review. Re-request the bot to review updated code.

When a developer replies to a Giteye inline comment, the **Pull Request Comments** webhook lets Giteye continue that thread. Giteye checks the comment ID against current review comments before sending it to the model.

## Configuration

Giteye reads `config.yaml` in its working directory by default. If the file is absent, configuration can be supplied through environment variables. YAML is loaded first and supported environment variables override it. Unknown YAML keys, malformed YAML, and invalid required URLs stop startup. The webhook secret and Gitea and AI connection settings are required.

See [config.example.yaml](config.example.yaml) and [.env.example](.env.example) for copyable examples.

### Global settings

| YAML key | Required | Default | Description |
| --- | --- | --- | --- |
| `listen_addr` | No | `:8080` | HTTP listen address. |
| `gitea.url` | Yes | — | Gitea base URL. A URL prefix is supported. |
| `gitea.token` | Yes | — | Bot access token. |
| `gitea.bot_username` | Yes | — | Username used to identify reviewer requests and Giteye comments. |
| `gitea.ignored_comment_authors` | No | `[]` | Usernames excluded from pull request discussion context. Inline review comments are unaffected. |
| `webhook.secret` | Yes | — | Secret for verifying Gitea webhook signatures. |
| `ai.base_url` | Yes | — | OpenAI-compatible API base URL, such as `https://api.openai.com/v1`. |
| `ai.api_key` | Yes | — | API key for the model endpoint. |
| `ai.model` | Yes | — | Model name sent to Chat Completions. |
| `review_language` | No | `en` | Language requested for review output. |
| `system_prompt_override` | No | Empty | Replaces the built-in system prompt. Use only if you intend to provide all review and output-format instructions yourself. |
| `system_prompt_addition` | No | Empty | Appends instructions to the built-in or replacement system prompt. |
| `notify_on_failure` | No | `true` | Whether to post a generic pull request comment after a hard review failure. Details remain in service logs. |
| `max_concurrent_reviews` | No | `4` | Maximum active reviews across all pull requests. Values below 1 use the default. |
| `max_tool_rounds` | No | `6` | Maximum model rounds that may request MCP tools. Values below 1 use the default. |
| `log_api_requests` | No | `false` | Logs request metadata for AI and MCP calls. It does not log prompts, diffs, arguments, or results. |

### MCP settings

| YAML key | Required | Default | Description |
| --- | --- | --- | --- |
| `mcp.url` | No | Empty (disabled) | Streamable HTTP endpoint for the MCP server. |
| `mcp.token` | No | Empty | Optional credential sent to the MCP server. |
| `mcp.auth_header` | No | `Authorization` when a token is set | HTTP header for `mcp.token`. If this is `Authorization` and the token has no space, Giteye prefixes it with `Bearer `. |
| `mcp.allowed_tools` | No | `[]` | Exact tool names allowed even when the server does not mark them read-only. This explicitly opts those tools in. |
| `mcp.enabled_tools` | No | Omitted | Restrict exposed MCP tools to these exact names. An empty list exposes none. Read-only checks and `allowed_tools` still apply. |

### Request and MCP limits

All byte limits are bytes. Values below 1 use the default, so limits cannot be disabled with zero.

| YAML key | Default | Description |
| --- | ---: | --- |
| `limits.webhook_payload_bytes` | 2 MiB | Maximum webhook body accepted for signature verification. |
| `limits.review_context_bytes` | 256 KiB | Maximum pull request context sent to the model. Large diffs are segmented within this budget. |
| `limits.gitea_review_comments_bytes` | 32 MiB | Maximum response size for each Gitea inline review-comment API page. |
| `limits.mcp_tool_result_bytes` | 64 KiB | Maximum MCP result passed to the model. Oversized results are replaced with a bounded error. |
| `limits.mcp_tool_list_pages` | 32 | Maximum pages fetched during MCP tool discovery. |
| `limits.mcp_discovered_tools` | 256 | Maximum tools accepted from MCP discovery. |
| `limits.mcp_exposed_tools` | 128 | Maximum tool definitions sent to the model. |
| `limits.mcp_tool_schema_bytes` | 64 KiB | Maximum size of one discovered tool schema. |
| `limits.mcp_total_schema_bytes` | 256 KiB | Maximum combined size of schemas sent to the model. |

### Per-repository settings

Repository overrides are keyed by exact `owner/repository` name. They can set `review_language`, `system_prompt_override`, `system_prompt_addition`, and `notify_on_failure`. Omitted values inherit the global setting.

```yaml
repositories:
  example/project:
    review_language: en
    system_prompt_addition: "Prefer concise comments."
    notify_on_failure: false
```

### Environment variables

These variables override global settings in YAML:

| Environment variable | YAML setting |
| --- | --- |
| `GITEYE_LISTEN_ADDR` | `listen_addr` |
| `GITEA_URL` | `gitea.url` |
| `GITEA_TOKEN` | `gitea.token` |
| `GITEA_BOT_USERNAME` | `gitea.bot_username` |
| `WEBHOOK_SECRET` | `webhook.secret` |
| `AI_BASE_URL` | `ai.base_url` |
| `AI_API_KEY` | `ai.api_key` |
| `AI_MODEL` | `ai.model` |
| `REVIEW_LANGUAGE` | `review_language` |
| `MCP_URL` | `mcp.url` |
| `MCP_TOKEN` | `mcp.token` |
| `MCP_AUTH_HEADER` | `mcp.auth_header` |
| `MCP_ALLOWED_TOOLS` | `mcp.allowed_tools`, comma-separated |
| `MCP_ENABLED_TOOLS` | `mcp.enabled_tools`, comma-separated; empty exposes no MCP tools |
| `GITEYE_LOG_API_REQUESTS` | `log_api_requests`, `true` or `false` |

Prompts, failure notification policy, concurrency, tool rounds, limits, and repository overrides are configured in YAML only.

## Container images and updates

Images are published to `ghcr.io/fidarit/giteye` for `linux/amd64` and `linux/arm64`.
Use `v1` for the latest stable v1 release, or pin an exact tag such as `v1.0`.
The default branch publishes `edge`; prereleases use their exact version tag.

After changing the image tag, run:

```sh
docker compose pull && docker compose up -d
```

## Model providers

Giteye uses the OpenAI Chat Completions API through an OpenAI-compatible endpoint. Set `ai.base_url`, `ai.api_key`, and `ai.model` for the provider you choose. Compatibility depends on the provider supporting the request fields used by Giteye, including JSON object output and, when MCP is enabled, function tool calls. No provider is bundled with Giteye.

## MCP integration

Giteye provides an internal tool for short working notes within one model conversation. Notes remain in the conversation and are not shared across separate review conversations or published.

MCP is optional. Leave `mcp.url` empty to disable it. When configured, Giteye connects over Streamable HTTP and discovers tools through `tools/list`. By default, only tools marked with the MCP `readOnlyHint` annotation are offered to the model. Exact tool names in `mcp.allowed_tools` explicitly opt in tools without that annotation.

To limit which MCP tools Giteye exposes, set `mcp.enabled_tools`, for example `get_file_contents`, `get_dir_contents`, `issue_read`, and `commit_read`. Omitting the setting leaves eligible tools unrestricted; an empty list exposes none. The filter also applies to tools opted in through `mcp.allowed_tools` and does not change the MCP server or Giteye's internal tools.

Treat the MCP server and its tool descriptions as trusted inputs. An annotation is not a security boundary. Giteye sends selected tool arguments to that server and sends returned results to the model endpoint. Avoid exposing write-capable tools unless you deliberately allow them and accept the consequences. Discovery or connection failures are logged and the review continues without MCP tools.

## Data flow and storage

```text
Gitea webhook ──> Giteye ──PR context and diff──> Gitea API
                       ├──review context──> model endpoint
                       ├──tool arguments/results──> optional MCP server and model
                       └──reviews, replies, resolutions──> Gitea API
```

Giteye holds incoming webhooks and review context in process memory. It has no database, does not clone repositories, and does not persist request payloads or model conversations. Delivery deduplication state is also in memory and is cleared on restart. Gitea stores the reviews and comments Giteye posts.

The model endpoint receives pull request metadata, diffs, review history, discussion and inline comments, and the configured system instructions. A thread reply sends the current diff, pull request metadata, and the active thread. When MCP is enabled, tool definitions go to the model, selected arguments go to the MCP server, and returned results go back to the model. Provider retention depends on each service's policies.

Logs go to standard output and include operational metadata and failure causes. Optional API request logging adds request metadata such as size, status, duration, and token counts. Prompts, diffs, tool arguments, and results are not logged. Configured credentials are redacted from error messages.

## Security and privacy

Giteye verifies the raw webhook body with HMAC-SHA256 using `X-Gitea-Signature` before decoding it. The webhook size is bounded. The built-in prompt treats pull request content and tool output as untrusted input, but this instruction is not a sandbox and cannot guarantee protection from prompt injection.

Self-hosting controls where Giteye runs, but it does not control data retention at external model providers or MCP servers. Review content can include private source code and internal discussion. Select providers and retention settings appropriate for that data.

Use a dedicated Gitea bot with access only to repositories it should review. Keep credentials out of source control and use HTTPS for webhook delivery. By default, MCP exposes only tools marked with `readOnlyHint`, but server annotations are not a security boundary. Only configure MCP servers and tools you trust. Giteye does not modify repository source code.

## Limitations

- **AI reviews are advisory.** Results are probabilistic, can include false positives, and can miss real defects. Quality depends on the selected model. Review findings with a human before acting on them.
- **Provider compatibility and context are bounded.** The model endpoint must support Chat Completions JSON object output, and MCP tool calling when MCP is enabled. Large diffs are segmented, but context limits still apply and a segment or pull request with oversized metadata can fail. Giteye cannot guarantee a complete analysis.
- **Review work is in memory.** There is no persistent queue. A restart loses active and waiting jobs and webhook deduplication state. A newer event for the same pull request cancels its active review. Invalid model output gets one validation retry. Gitea or model failures can leave a review incomplete; optional MCP failures continue without MCP tools.
- **Run one instance for predictable coordination.** Review concurrency and duplicate-delivery suppression are process-local. Multiple replicas do not share a queue or deduplication state and can process retried webhook deliveries more than once.
- **External services receive review data.** Pull request content goes to the configured model provider, and selected MCP data goes to the configured MCP server. Review [Data flow and storage](#data-flow-and-storage) and [Security and privacy](#security-and-privacy) before enabling these integrations.

## Troubleshooting

- **No review starts.** Confirm Gitea sends **Pull Request Review Request**, the requested reviewer matches `gitea.bot_username`, and the event action is `review_requested`. Opening or synchronizing a pull request is not a trigger.
- **A thread reply gets no response.** Confirm **Pull Request Comments** is enabled. Giteye responds only when the comment belongs to an active inline review thread started by Giteye.
- **Gitea rejects a webhook.** Confirm the webhook secret matches and Gitea sends the `X-Gitea-Signature` header for the raw request body.
- **The model request fails.** Check the endpoint URL, API key, model name, provider support for Chat Completions JSON output, and the service logs.
- **An inline finding is missing.** Giteye posts comments only when the file and new-side line resolve to the current diff. Invalid anchors are dropped.
- **A pull request exceeds context limits.** Giteye segments large diffs, but pull request metadata and history still need to fit within `limits.review_context_bytes`.

## Development

```sh
go test ./...
go vet ./...
go build ./cmd/giteye
```

To run locally, provide the required environment variables or a `config.yaml`, then use:

```sh
go run ./cmd/giteye
```

The `-config` flag selects a YAML file. It defaults to `config.yaml`, which is optional when all required settings are provided through environment variables.

## License

Giteye is licensed under the [MIT License](LICENSE).
