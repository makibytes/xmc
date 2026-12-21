# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

XMC (Xenomorphic Message Client) is a unified command-line interface for sending and receiving messages to/from different Message and Streaming Brokers. The broker backend is selected at **build time** using Go build tags (`artemis`, `aws`, `azure`, `google`, `ibmmq`, `kafka`, `mqtt`, `nats`, `pulsar`, `rabbitmq`, `redis`). Each flavor produces its own binary (`amc`, `awsmc`, `azmc`, `gmc`, `imc`, `kmc`, `mmc`, `nmc`, `pmc`, `rmc`, `redmc`) with its own environment variable prefix. The goal is to support a common set of features across different protocols and brokers, comparable to the JMS API.

## Building

Build for a specific broker using build tags:

```bash
go build -tags artemis -o amc .    # Apache Artemis (AMQP 1.0)
go build -tags ibmmq -o imc .      # IBM MQ, but needs a container with the proprietary C files
go build -tags kafka -o kmc .      # Apache Kafka
go build -tags mqtt -o mmc .       # MQTT Brokers
go build -tags nats -o nmc .       # NATS / JetStream
go build -tags pulsar -o pmc .     # Apache Pulsar
go build -tags rabbitmq -o rmc .   # RabbitMQ v4+ (AMQP 1.0)
go build -tags redis -o redmc .    # Redis (Streams)
go build -tags google -o gmc .     # Google Cloud Pub/Sub
go build -tags aws -o awsmc .      # AWS SQS + SNS
go build -tags azure -o azmc .     # Azure Service Bus
```

Default build (without tags) will fail with "No broker loaded" error at runtime.
All builds shall be triggered automatically in github workflows.

## Testing

Unit tests (no broker required):

```bash
go test ./cmd/ ./log/ ./broker/ ./broker/backends/ ./broker/amqpcommon/ ./broker/tlsutil/ ./mcp/
go test -tags redis ./broker/redis/   # tagged unit tests (no broker) for a flavor, e.g. Redis's blockingRead
```

`cmd`'s `TestMain` points `HOME` at a temp dir: tests exercise code that persists shell history and `/model`/`/effort`/… settings, which must never touch a developer's real `~/.xmc`.

Integration tests use the bats testing framework (included in `test/bats/`) and require a local Artemis broker:

```bash
# Start Artemis with Docker:
docker run --name artemis -d -p 8161:8161 -p 5672:5672 apache/activemq-artemis:latest-alpine

# Run tests:
./run-tests.sh
```

Test files are in `test/*.bats`. Default credentials for Artemis: `artemis/artemis`.

## Linting

`golangci-lint run` (config in `.golangci.yml`). Run once per build tag — `broker/*.go` entry files are mutually exclusive per tag, so linting multiple tags at once causes redeclaration errors:

```bash
golangci-lint run                        # tag-less shared code (cmd/, log/, broker/backends/, broker/amqpcommon/)
golangci-lint run --build-tags=artemis   # repeat per broker tag
```

CI runs this as a matrix over every tag except `ibmmq` (needs the proprietary IBM MQ C client libraries from `build/ibmmq`) via `.github/workflows/lint.yml`.

## Architecture

### Build-Time Broker Selection

The project uses Go build tags to compile only one broker backend per binary:

- `broker/*.go` files (e.g., `artemis.go`, `kafka.go`) use `//go:build <tag>` to implement `GetRootCommand()` for their respective brokers
- `main.go` calls `broker.GetRootCommand()` which returns `nil` if no broker tag was specified
- Each broker implementation lives in `broker/<broker-name>/` subdirectory
- `broker/stub.go` has a negative build constraint that must list every tag; update it when adding a new broker

### Adapter Pattern

Each broker provides adapters implementing the backend interfaces:

- `QueueBackend` interface (`broker/backends/queue.go`) - for queue operations (send, receive, peek, request)
- `TopicBackend` interface (`broker/backends/topic.go`) - for topic operations (publish, subscribe)
- `ManageableBackend` interface (`broker/backends/queue.go`) - optional, for management operations (list, purge, stats)
- `ManageableTopicBackend` interface (`broker/backends/topic.go`) - optional, for topic management (list topics)
- `RequestReplyBackend` interface (`broker/backends/request.go`) - optional, native request/reply (Artemis: server-side selector match on shared reply queue; NATS: private per-request reply stream, auto-deleted; IBM MQ: temporary dynamic reply queue + CorrelId match). Others use the broker-neutral default in `backends.Request`. The `reconnectingQueue` wrapper implements it by dispatching through `backends.Request` on the inner adapter so shell/AI mode keeps the native path.
- `BrowseBackend` interface (`broker/backends/queue.go`) - optional, true non-destructive peek cursor (Artemis: AMQP copy-mode receiver; RabbitMQ: Management API `get` with `ackmode=ack_requeue_true`, falling back to stateless Receive when a selector is set or the API is unavailable; NATS: GetMsg by stream sequence; Redis: XRANGE cursor; Azure: native PeekMessages cursor; IBM MQ: MQOO_BROWSE + BROWSE_FIRST/NEXT). Brokers without it fall back to stateless Receive(ack=false), where `peek -n 0` repeats the head message; the native-or-fallback dispatch is centralized in `backends.Browse(ctx, qb, opts)` (mirrors `backends.Request` above), used by both `cmd/receive.go` and `mcp/tools.go`.

Entry point files (`broker/artemis.go`, etc.) fill in a `cmd.BrokerSpec` struct and call `cmd.NewRootCommand(spec)` which wires up all commands, flags, and the verbose toggle. Management subcommands are specified via `ManageSpec` on `BrokerSpec`; `NewRootCommand` builds the `manage` command tree from it, and the shell builds a fresh one per pipeline invocation for clean IO routing.

### Shared AMQP Code

Artemis and RabbitMQ both use AMQP 1.0. Shared logic is in `broker/amqpcommon/`:
- `connect.go` - AMQP connection with SASL authentication and TLS support
- `receive.go` - Message receive with timeout, acknowledge/release, selectors, and durable subscriptions; destructive reads (`Acknowledge: true`) go through `link_cache.go`'s `ReceiverCache`
- `message.go` - `BuildMessage` (AMQP 1.0 message construction: metadata mapped to the native property slots, unset fields omitted from the wire instead of sent as empty strings) and AMQP → backend Message conversion
- `link_cache.go` - `SenderCache`/`ReceiverCache`: AMQP links are attached once per adapter and reused across calls instead of attach/detach per message (a real cost on every message-loop command: `send -l`, `receive -n 0`, `subscribe`, `move`, `reply`, `forward`, `bridge`). Deliberate carve-out: non-destructive reads (`Acknowledge: false`, i.e. peek) always bypass the cache via `receiveOnce`, replicating the pre-caching attach→receive→release→detach cycle — caching a *released* link keeps it attached with outstanding credit, so the broker prefers redelivering to that same link instead of making the message visible to an independent second peeker. Do not "optimise" peek onto the cache; it was tried and breaks that guarantee (caught by `TestArtemis_QueuePeek`/`TestArtemis_QueueRepeatedPeek`).

Broker-specific differences (Artemis routing annotations, RabbitMQ exchange routing + subscription queues) remain in their respective packages. RabbitMQ 4.x AMQP 1.0 (address v2) cannot consume from an exchange, so `rabbitmq.TopicAdapter.Subscribe` declares a backing queue via the Management API (`<group>.<key>` for groups, `xmc-durable-<key>` for durable, expiring `xmc-sub-*` for ephemeral), binds it with the topic as binding key, and consumes from `/queues/<name>`; v2 address segments are percent-encoded like the official RabbitMQ clients.

### Shared Helpers

- `broker/backends/naming.go` - `RandomSuffix()` (crypto/rand hex), `SubscriptionName(opts)` (group / durable / ephemeral naming convention), and `ScopedSubscriptionName(opts, sep)` (group form additionally scoped by topic, for brokers whose subscription namespace is global: AWS queue names, Google subscription IDs)
- `broker/backends/properties.go` - `StringifyProps()`, `PropMessageID`/`PropCorrelationID`/`PropReplyTo`/`PropContentType` constants (the cross-broker metadata contract; its comment lists the steps for adding a field)
- `broker/backends/metadata.go` - the single place a received `Message` becomes `SendOptions`/`PublishOptions` (`Message.SendOptions`/`PublishOptions`, used by `forward`, `move` and the NDJSON import), plus `PriorityOr`, `RemainingTTL`, `AgedTTL`. `Message.Priority` is a `*int` (nil = the source has no priority, never relayed as 0); `Message.TTL` is the *remaining* lifetime in ms; `Subject`/`Timestamp` are mapped natively only where a slot exists. `metadata_test.go` and `cmd/ndjson_metadata_test.go` reflect over the struct fields, so a new field that a relay path doesn't carry fails the build
- `broker/backends/capabilities.go` - per-flavour declaration of the optional metadata (`Field`: priority, persistent, ttl, subject, key, timestamp; `Caps<Flavour>` with `Stores`/`TopicStores`/`Reports`/`Selectors`), the single source for three things: `BrokerSpec.Capabilities` (each entry file sets `&backends.Caps<Flavour>`; `TestEveryBrokerEntryFileDeclaresCapabilities` enforces it) drives the stderr note for an explicit flag the broker ignores (`warnUnsupportedFlags`) and the once-per-field note when imported NDJSON records carry something the target cannot store (`dropNotifier`, via the command context — `Advisory` fields persistent/timestamp never warn); the generated matrix in `docs/BROKERS.md` (`go test ./broker/backends -run CapabilityMatrix -update` rewrites it, the test fails on drift); and each flavour's `capabilities_test.go` pins `Reports` to what its adapter's conversion really fills in (IBM MQ's runs only in the build container)
- `broker/backends/timeout.go` - `TimeoutDuration(timeout, wait)` (shared timeout semantics)
- `broker/backends/errors.go` - `ErrNoMessageAvailable` (shared no-message sentinel) and `IsNoMessage(err)` (the sentinel or a bare per-call wait deadline — the AMQP backends surface an empty poll as `context.DeadlineExceeded`; check `ctx.Err()` first when the caller has its own deadline)
- `broker/backends/browse.go` - `Browse(ctx, qb, opts) (Browser, error)` (native `BrowseBackend` cursor when the adapter has one, else a stateless-Receive fallback; see the `BrowseBackend` bullet above)
- `broker/backends/common.go` - `RegisterCommonFlags` (server/user/password persistent flags with env-var binding; used by every non-cloud broker entry file)
- `cmd/root.go` - `BrokerSpec` + `NewRootCommand()` (shared CLI skeleton for all entry files); `TargetResolver`/`TargetSpec` for broker-specific address resolution; `ExchangeRouting` to toggle `-e/-q` flags (RabbitMQ); `ProduceFlags`/`ConsumeFlags`/`ProduceExtra`/`ConsumeExtra` hooks for per-message broker-specific flags (e.g. QoS, FIFO, routing-type); `PersistentPreRunE` loads the config fallback, hands `Capabilities` to the commands and then silences cobra's usage text (required-flag and flag-group errors are validated first, so only a mistyped command line shows usage, never a runtime failure); `SilenceErrors` leaves the single `Error: …` line to `main`
- `cmd/manage.go` - `ManageSpec` + `ObjectType` + `ManageAction` + `BindAction` + `NewManageCommand()` (shared manage subcommand builder with standardised output via `c.OutOrStdout()`; `ObjectType` declares browsable object types with generic `ObjectNode` list; supports list/purge/stats, create/delete/update for queues, topics, exchanges, and bindings, plus create-less asymmetric actions like `UpdateQueue`/`EnableQueue`/`DisableQueue` (Artemis) and `DeleteConsumerGroup` (Kafka — no create counterpart, since Kafka creates groups implicitly); fresh command built per shell invocation for clean IO routing. `ObjectType` also declares the AI-shell sidebar's per-broker hotkey eligibility — `Singular`, `Drain`, `SendViaTopic(nodeKind string) bool`, `Publish`, `ChildKind` — set once by each broker entry file; this is the single source of truth the shared TUI code (`cmd/aikeys.go`, `cmd/aisidebaractions.go`) reads instead of matching on `Label` strings, so a new broker can't silently render a sidebar window with no working hotkeys)
- `cmd/produce.go` - `registerProduceFlags`, `parseProduceFlags`, `runProduce` (shared producer logic for send/publish)
- `cmd/command.go` - `WrapQueueCommand`/`WrapTopicCommand` adapter factories with lazy connection, both thin wrappers over the generic `wrapCommand[T Closeable]`
- `cmd/shell.go` - `NewShellCommand` — interactive REPL with persistent connection, readline, history, deep cobra-tree autocomplete (subcommands + flags); every line except `exit`/`quit` goes through `shellSession.executePipelineIO`, the same executor the AI shell's command mode uses, so the two behave identically
- `cmd/aicmd.go` - `NewAICommand` — standalone AI shell command (builds its own session, runs the Bubble Tea TUI directly)
- `cmd/pipeline.go` - pipeline parser/executor: split, classify verb vs external, coalesce, wire `os.Pipe`, run via `errgroup`; semicolon-separated commands run sequentially (stop on first error). `shellVerbs` + `verbAliases` (`put`→send, `get`→receive, `respond`→reply) are the single verb registry — `canonicalVerb` resolves aliases so every verb-keyed decision (NDJSON injection, background eligibility, sidebar refresh, destructive warning) treats an alias like its verb; `TestShellVerbs_CoverCobraTree` pins it to the commands `NewRootCommand` registers. `ping` and `help [verb]` run in-process (`writeShellHelp` prints only shell-usable flags, never executing `rootCmd`); a `!`-escaped line or one with no verb runs verbatim in `$SHELL` (so `a || b` works); external commands are killed on context cancel (Esc)
- `cmd/reconnect.go` - `reconnectingQueue`/`reconnectingTopic` wrappers with capped exponential backoff (`cenkalti/backoff/v4`) — or, with `ReconnectOptions.Pace`, on the caller's clock (the AI shell's `connGate`); `isConnectionError` classifies errors so only genuine transport failures trigger reconnect
- `cmd/ai.go` - `aiSession`, conversation history, predicates (`isDestructive`, `mutatesObjects`, `mutatesMessages`, `isManageList`, `isMessageRead` — per pipeline stage on the parsed canonical verb, applied via `anyCommand(line, aliases, pred)` after alias expansion, so an alias for `manage purge` is flagged destructive; `destructiveCommands` derives the system prompt's destructive list from the real `manage` tree), `execCapture` (foreground output: stdout/stderr interleaved in write order for the transcript, 64 KB display budget, plus 2 KB per-stream tails for the AI feedback; mutex-guarded since pipeline stages write concurrently), feedback loop; the broker topology for the system prompt is fed from the sidebar's own listing (`setTopology` via `writeObjectList`, the same text `manage list` prints) — a request never waits for a second listing
- `cmd/aitui.go` - Full-screen Bubble Tea TUI for AI shell: model struct, `Update()`/`View()`, layout math, styles, status bar, transcript rendering. Dual-mode input (`ask>` AI / `<binary>>` direct command, toggled with Esc), Tab autocomplete (reuses shell completer), Up/Down history recall (shared shell history file), spinner, streaming tokens, propose/edit/execute flow, auto-fix on error (re-proposes corrected command up to `maxFixAttempts`), N-window sidebar with per-broker object types (Shift+Tab browse — never into a sidebar hidden by a <90-column terminal, tree-child rows navigable via the same up/down as top-level rows, `Enter` inserts the (shell-quoted) name at the input cursor, `c` create, `d` delete, `p` peek, `P` purge/publish, `S` send, `R` receive, `/` filter, `s` sort, `Space` collapse, `x` tree-toggle, `r` refresh), status bar hint line scrolls horizontally when too wide for the terminal instead of clipping and collapses to just `Enter`/`Esc` while a sidebar prompt is active, live output preview of the running foreground command, connection probe with title-bar URL colouring. Line-editor conventions: Ctrl+C clears a non-empty input and quits on an empty one (Ctrl+D likewise), Ctrl+L clears the display, Home/End move the cursor when the input holds text and scroll the transcript otherwise. The transcript is wrapped with `wrapText` (`x/ansi.Wrap`, linear and hard-breaking) — reflow's wordwrap was quadratic in word length, and unbroken payloads (minified JSON, NDJSON, base64) froze every repaint
- `cmd/aikeys.go` - Key-event routing: `handleKey`/`handleKey*` per-state dispatch, slash commands, sidebar create/delete prompts (text entry via `typedText`: pasted text verbatim without bubbletea's `[…]` paste brackets, Alt-chords ignored, rune-aware Backspace, Ctrl+U), broker-objects loading/refresh, autocomplete, copy-to-clipboard (⧉ markers are resolved by counting from the top, so `/clear`, `/reset` and transcript trimming drop the matching `copyItems`), proposal freezing/rendering (each command appears once — the cmd-mode echo or the accepted `▶ cmd ✓` line carries its ⧉)
- `cmd/aiconn.go` - `connState`, broker connection probe and the AI shell's **single reconnect clock**: the title-bar countdown (capped exponential backoff, `/connect`/`/disconnect`, `r` on a sidebar window) paces every connection. While the broker is unreachable the sidebar's periodic refresh stops and reloads once the probe succeeds (`connDown`, `resumeSidebar`); `connGate` is shared with the session's reconnecting adapters (`ReconnectOptions.Pace`), so foreground commands, sidebar actions and background processes wait for the same countdown instead of backing off on their own; a connection error seen by an adapter (`connLostMsg`), a sidebar listing, a command or an action starts the countdown via a confirming probe (`noteConnFailure`, at most one per 30 s)
- `cmd/airun.go` - AI request/execution lifecycle: `startAIRequest`/`handleAIDone` (LLM round-trip), `startExecution`/`handleExecDone` (run the proposed command, feed results back into history), `/model`/`/effort` handlers. The invariant: whatever happens — provider error, panic, hang, late result — the UI returns to idle with the outcome on screen. Contexts (`aiCancel`, `execCancel`, a background process's `cancel`) are created on the UI goroutine together with the work, so Esc cancels from the first instant; `guard` (`cmd/aiguard.go`) turns a panic in any background Cmd into its done message; an `aiWatchdogMsg` (request timeout + 15 s) ends a wedged AI request; Esc on a command or sidebar action that ignores its context arms an `execAbandonMsg` (2 s, or a second Esc) after which the UI stops waiting and the late result is dropped by `execGen`; connection errors are never sent to the AI for auto-fix
- `cmd/aiproc.go` - Background process management for `--for`-bounded commands started from the AI TUI: each gets its own dedicated broker adapter (never shares the foreground session's), tracked for cancellation and `Processes` sidebar display; stdout and stderr are captured into the process's output buffer (viewed with Enter or `p`), and unseen stderr renders the process name in red until viewed. Pane keys follow the object windows: ↑↓/j/k move (`k` never kills), `K` kill, `d` remove, `P` purge finished, `D` remove all; completion is announced in the transcript (output dumped inline when the sidebar is hidden). `processName` uses the verb's real flag definitions to skip flag values (`receive --for 1h q` → `receive q`)
- `cmd/aituisidebar.go` - Sidebar `View()`-side rendering: per-window layout/collapse planner, object list rendering with filter/sort/tree-view, byte-count formatting
- `cmd/aiclient.go` - `aiClient` interface + provider implementations (Anthropic, OpenAI-compatible, Gemini — API key in the `x-goog-api-key` header, never the URL, which Go's transport errors print) via stdlib `net/http`; provider-aware `low`/`medium`/`high` effort maps to each current API's native reasoning controls and falls back to temperature for legacy/custom models; `isReasoningModel` detects OpenAI's o1/o3/o4/gpt-5/codex family to swap `max_tokens`→`max_completion_tokens` and omit `temperature`; every provider failure is reduced to one line by `apiError` (`parseAPIError` understands the Google/OpenAI/Anthropic/OpenCode/Kilo error shapes, `explain` adds a hint — a rejected key names the environment variable it came from) and `doWithRetry` retries only 408/429/5xx/transport errors, never a quota-exhausted 429 (`FreeUsageLimitError`, `insufficient_quota`) or a Retry-After beyond 20 s; a 200 that is not an event stream becomes an error or its plain completion, never silence
- `cmd/aiconfig.go` - YAML config loading (`~/.xmc/<binary>.yml`), AI provider resolution (`providerOrder` is the auto-detection order: OpenRouter, OpenCode, Anthropic, OpenAI, Gemini, xAI, DeepSeek, Mistral, then Kilo Code Gateway — `keyless`, so with no key at all `kilo-auto/free` is used, rate-limited per IP; `ai.provider` pins one; a model saved without `ai.provider` is ignored when a gateway (`aggregator`) is auto-picked; `/model` saves provider and model together; Gemini reads only `GEMINI_API_KEY`), `auto-update-objects`/`auto-update-messages` sidebar refresh config; `/model`, `/effort` (`ai.effort`, applied even when chosen before the client exists), `/refresh` and `J`/`Y` persist their choice via `saveAIConfigKey(s)`
- `cmd/aiprompt.go` - `buildCapabilities` (walks cobra tree), `systemPrompt` (strict syntax rules for the AI, pipeline framing, NDJSON schema), `extractCommand` (strips binary prefixes like `./rmc`, `rmc`, `xmc` so commands run in-process); broker-specific documentation is embedded from `docs/<broker>.md` via `broker.AIDoc()` into the system prompt — keep these compact (token-efficient reference cards, not tutorials)
- `cmd/aipaths.go` - config dir paths (`~/.xmc/` / `%LOCALAPPDATA%\xmc\`), per-binary file naming

### Command Structure

Uses `spf13/cobra` for CLI:
- Root command provides persistent flags (`--server`, `--user`, `--password`, `--verbose`, TLS flags)
- Environment variables prefixed per flavor: `AMC_` (Artemis), `IMC_` (IBM MQ), `KMC_` (Kafka), `MMC_` (MQTT), `NMC_` (NATS), `PMC_` (Pulsar), `RMC_` (RabbitMQ), `REDMC_` (Redis), `GMC_` (Google Pub/Sub), `AWSMC_` (AWS SQS+SNS), `AZMC_` (Azure Service Bus)
- Queue commands: `send`, `receive`, `peek`, `request`, `reply`, `move`
- Topic commands: `publish`, `subscribe`
- Cross-topology relays: `forward`, `bridge` — registered once per broker (a queue-named and topic-named command sharing one name would silently shadow each other in cobra) and default to a queue; on brokers with both models, `forward` takes `--from-topic`/`--to-topic` and `bridge` takes `--topic` to select a topic endpoint instead, so a relay can cross topologies (e.g. queue → topic) or stay within one. Topic-only (Kafka) and queue-only (IBM MQ) brokers force their sole topology and omit these flags.
- Interactive: `shell`/`sh` (REPL with persistent connection, pipelines, auto-reconnect, deep autocomplete)
- AI shell: `ai` (standalone command — full-screen Bubble Tea TUI with natural-language → xmc command translation via LLM; dual input mode: `ask>` for AI prompts and `<binary>>` for direct xmc commands, toggled with Esc; Tab autocomplete in command mode; Up/Down history recall; connection probe with title-bar URL; N-window broker-object sidebar with Shift+Tab browse, `c`/`d`/`p` hotkeys (`p` peeks selected queue without confirmation), `P`/`S`/`R` hotkeys on queue-shaped windows declared via `ObjectType.Drain`/`SendViaTopic`/`Publish` (see `cmd/manage.go` above) — Queues and Streams (`P` purges with a confirm prompt, `S` prompts for a single-line payload and sends/publishes it, `R` receives — consumes/acknowledges — one message with the same display as `p` but destructive); Artemis Addresses and RabbitMQ Exchanges get `S` only (no `P`/`R` — neither has a reliable 1:1 mapping to a same-named queue), though the two differ in exactly when: Artemis restricts `S` to MULTICAST addresses (`SendViaTopic: nodeKind == "multicast"`, `broker/artemis.go`) while RabbitMQ Exchanges allow it unconditionally (`broker/rabbitmq.go`); the `S`/send payload prompt accepts Space as ordinary input, and while it (or any create/delete/purge prompt) is active the status bar shows only `Enter`/`Esc`, not the window's normal hotkeys; on Topics windows `P` publishes to the selected top-level topic, or purges a selected Subscription child (Azure/Google only — a genuine message-storing object, unlike AWS's routing-pointer subscriptions), where `p`/`R` also apply (peek/receive by `(topic, subscription)`); tree-view child rows are selectable like top-level rows (`Enter` inserts their name; action hotkeys still only fire on the row kind they support — e.g. `d` never fires on a RabbitMQ binding or NATS consumer child); inline command cards; shared shell history; quit via `/exit` or Ctrl+C)
- Configuration: `~/.xmc/<binary>.yml` YAML config for AI settings, broker-auth fallback (flag > env > YAML > default), sidebar auto-refresh (`auto-update-objects`, `auto-update-messages` — both default true), and command aliases (`aliases:` map with `$1`/`$2`/`$@` substitution)
- History: shared readline history per binary (`<binary>-sh.log` in `~/.xmc/`; AI-executed commands are appended to the same file)
- Connectivity: `ping` (all brokers; connects and reports reachability)
- MCP server: `mcp` (all brokers; serves broker operations as MCP tools over stdio, or Streamable HTTP with `--http :8080` for in-cluster deployment via `Dockerfile.mcp` + `deploy/kubernetes`)
- Resilience: `--reconnect` (auto-reconnect with exponential backoff for long-running commands; only triggers on real connection/network errors, not application errors)
- Exchange routing (RabbitMQ): `-e`/`--exchange` and `-q`/`--queue` on send/publish (`--exchange`/`--queue` on receive/subscribe, long-form only since `-q`=quiet there; `--queue-name` is a deprecated alias); defaults: send→`/queues/<to>`, publish→`/exchanges/amq.topic/<to>`; AMQP 1.0 v2 addresses always win
- Management commands: `manage list`, `manage purge`, `manage stats`, `manage create-queue`, `manage delete-queue`, `manage update-queue`, `manage enable-queue`/`disable-queue` (Artemis), `manage create-topic`, `manage delete-topic`, `manage update-topic` (Kafka: `--partitions`/`--config`, Changed-flag partial update like update-queue), `manage create-exchange`, `manage delete-exchange`, `manage bind-queue`, `manage unbind-queue` (bind target noun per broker via `BindAction.TargetNoun`: RabbitMQ exchange, Artemis address), `manage delete-consumer-group` (Kafka; no create counterpart — groups are created implicitly)
- Output: `-J` JSON, `-F`/`--format` template, or `--ndjson` lossless records, shared across read commands
- Bulk/load: `-l`/`--lines`, `--ndjson` (input), `-n`/`--count` repeat, `--rate` throttle on send/publish; `-n 0` drains on read commands
- Streaming: `forward` (continuous relay, optional `-x`/`--command` shell command), `bridge` (cross-broker relay via subprocess NDJSON streaming, `--to '<target command>'`), `--for <duration>` (time-bounded), `--stats` (live throughput) on read commands, `forward`, `bridge`, and `reply`
- Connection parameters apply globally across all commands

### Message Handling

- **Application Properties**: Key-value metadata set with `-P key=value`
- **MessageProperties**: AMQP protocol-level properties (message-id, user-id, etc.), shown in verbose mode only
- **Data**: Message payload, can be passed as argument or via stdin
- Output to stdout omits newline when redirected for binary data preservation
- **JSON output** (`-J`): Structured JSON output for receive, peek, subscribe, and request commands
- **Line-delimited mode** (`-l`): Read stdin line by line, send/publish each line as separate message
- **MessageID back-fill**: when the sender set no message ID, read commands back-fill it with the broker-assigned identity (SQS/Pub/Sub server ID, Pulsar `ledger:entry:partition`, Redis stream entry ID, NATS `stream:seq`, Kafka `topic:partition:offset`, Azure sequence number, IBM MQ `MQMD.MsgId` natively); a sender-set ID always wins; Artemis/RabbitMQ/MQTT put no server ID on the wire, so no back-fill there
- **NDJSON import** (`send`/`publish --ndjson`, hence `bridge --to`): the record wins and an explicitly passed flag (`-d`, `-Y`, `-T`, `-C`, `-R`, `--subject`, `-E`, `-K`, `-P`) fills the gaps (`produceFlags.recordSendOptions`); broker-specific `Extra` flags apply to every record; property numbers decode via `json.Number` so integers stay integers. `bridge` watches the target process and reports its exit status; an xmc `send`/`publish --ndjson` target (started with `XMC_BRIDGE_ACK=1`) prints `#xmc-ack 0` as hello and `#xmc-ack <n>` per stored record, the bridge waits for the hello before reading the source (a target that cannot start costs no message), keeps the unconfirmed records in a bounded window (`bridgeWindowRecords`/`bridgeWindowBytes`, resumes at half) and on failure or Ctrl-C prints exactly those to stdout as NDJSON (`handBack`) — at-least-once against a failing target, not against a hard kill of the bridge. Targets that never say hello (`cat`, filters) run unconfirmed as before (`recoverUndelivered`; `--no-ack` skips the hello wait; a stalled window degrades after `bridgeStallWait`, keeping the then-unconfirmed records for hand-back if the target later fails)
- **Key mapping** (`-K`): native partition key on Kafka/Pulsar; Google Pub/Sub `OrderingKey` (xmc-created subscriptions enable ordered delivery); AWS `MessageGroupId` on FIFO queues/topics (explicit `--message-group-id` wins); Artemis AMQP `group-id` (message grouping; not RabbitMQ, whose topic adapter already reads a key as routing key); Redis stream field `key`; all map back to `Key` on receive
- **TTL / Subject / Timestamp**: `Message.TTL` is the remaining lifetime (AMQP absolute-expiry or header TTL — Artemis/RabbitMQ never age the header, so `BuildMessage` sends both header TTL and `absolute-expiry-time` (Artemis expires on the latter by the producer's clock: `--no-absolute-expiry` opts out; RabbitMQ ignores it for expiry); a foreign producer's message without it relays its original TTL; IBM MQ `Expiry`, Azure `ExpiresAt`, MQTT 5 expiry, Kafka/Pulsar stored TTL minus record age); `Subject` is AMQP `subject` ↔ Azure `Subject`; `Timestamp` is written only to AMQP `creation-time` and Pulsar event time — never to Kafka (retention is judged by record timestamp). Broker limits are absorbed in the adapter: IBM MQ keeps IDs >24 bytes in a property, SQS/SNS pack properties past 10 attributes into `xmc-properties` and base64 non-text bodies (`JMS_SQSMessageType=byte`), NATS skips invalid header names
- **MQTT**: MQTT 5 by default (paho.golang) — application properties and metadata map to the native v5 slots (user properties, content type, correlation data, response topic, message expiry); `--mqtt-version 3` selects the legacy 3.1.1 client (paho.mqtt.golang), which has no slot for any of these — its send/publish reject metadata flags loudly instead of dropping them

### TLS Support

All brokers support TLS via persistent flags (`--tls`, `--ca-cert`, `--cert`, `--key-file`, `--insecure`).
- AMQP brokers (Artemis, RabbitMQ): auto-detect `amqps://` URL scheme
- Kafka: auto-detect `kafka+ssl://` URL scheme
- MQTT: auto-detect `ssl://` URL scheme
- Pulsar: auto-detect `pulsar+ssl://` URL scheme
- Shared TLS config in `broker/amqpcommon/connect.go` for AMQP brokers
- Kafka has its own TLS config in `broker/kafka/connect.go`
- Cloud brokers (Google, AWS, Azure) and IBM MQ handle TLS internally and do not use the shared TLS flags

### Management APIs

Each broker uses its native management API. Object types listed via `ManageSpec.Objects` appear as sidebar windows in AI shell (sidebar hotkeys: `c` create, `d` delete, `p` peek, `P` purge, `S` send, `R` receive, `/` filter, `s` sort, `x` tree-toggle, `Space` collapse, `r` refresh — eligibility for each is a declared field on `ObjectType`, not a label match; `P`/`S`/`R` apply to Queues/Streams windows, Artemis Addresses and RabbitMQ Exchanges — `S` only, never `P`/`R`, since neither has a reliable 1:1 mapping to a same-named queue — and Topics windows, where `P` means publish on a topic vs. purge on a Subscription child; the `S`/send and `P`/publish payload prompt accepts Space as a regular input character, and while any sidebar prompt is active the status bar hint line shows only `Enter`/`Esc`, not the underlying window's hotkeys):
- **Artemis**: Jolokia REST API (HTTP port 8161; GET for read/search, POST exec for operations with string/JSON args) — queues, addresses; purge, stats, create/delete queue (create takes `--address`, `--routing-type`, `--filter`, and common queue settings via QueueConfiguration JSON), update-queue (partial update; the broker treats an absent filter as "remove", so the current filter is re-read and preserved unless `--filter` is passed), enable/disable-queue, bind-queue (creates the queue under the address — Artemis has no re-bind), create/delete topic, create/delete address. Queue MBeans are resolved by search (`resolveQueueMBean`) because a queue's address may differ from its name.
- **RabbitMQ**: RabbitMQ Management API (HTTP port 15672) — queues, exchanges (hierarchical: exchange→binding→queue); purge, stats, create/delete queue, create/delete exchange, bind/unbind queue. Exchanges get sidebar `S` (publish via the exchange's routing) but not `P`/`R`, mirroring Artemis Addresses.
- **Kafka**: Admin client via `segmentio/kafka-go` — topics (partitions), consumer groups; create/delete/update topic (create: `--partitions`, `--replication-factor`, `--config`; update: `--partitions`/`--config`, only given settings change — partitions via `CreatePartitions`, increase-only; config via `IncrementalAlterConfigs`), topic stats (message count summed from each partition's watermark offsets via `Conn.ReadOffsets`; no per-topic consumer count — arbitrarily many independent groups may read one topic), delete-consumer-group (`Client.DeleteGroups`; group must have no active members, else a clear "the group is not empty"/"the group ID does not exist" error). No create-consumer-group: Kafka creates groups implicitly on first join, with no admin API to pre-create one. No purge: Kafka's truncate equivalent (`DeleteRecords`) has no client wrapper in `segmentio/kafka-go`, only the raw protocol API key.
- **IBM MQ**: No management commands (queue management via IBM tooling)
- **MQTT**: No management commands (MQTT has no broker management protocol)
- **NATS**: JetStream API — streams (hierarchical: stream→consumer); create/delete stream (with `--retention`, `--max-msgs`, `--subject`)
- **Pulsar**: Admin REST API (HTTP port 8080, `--admin-port` to override) — topics; create/delete topic (with `--partitions`); `--tenant`/`--namespace`/`--non-persistent` persistent flags with `ResolveTarget`
- **Redis**: `go-redis` commands — queues, topics; purge, stats, create/delete queue, create/delete topic; `--prefix`/`--maxlen` persistent flags with `ResolveTarget`
- **Google Pub/Sub**: Pub/Sub Admin API — topics, subscriptions; queue purge (seeks the `xmc-queue-` subscription to now) and `PurgeSubscription` (same seek, arbitrary subscription name — subscription names are globally unique, no topic needed); sidebar `p`/`R` on a Subscription child use `TopicBackend.Subscribe` with `Extra["subscription"]` and `Acknowledge` false/true (peek uses `Nack` — Pub/Sub has no true non-destructive peek)
- **AWS SQS+SNS**: Native SQS/SNS APIs — queues, topics; native purge, queue stats; SNS subscription children are routing pointers (`Kind` = SNS protocol, not `"subscription"`) to an already-listed SQS queue — no sidebar Subscription hotkeys apply
- **Azure Service Bus**: Admin API — queues, topics (hierarchical: topic→subscription); queue stats, purge by draining; `PurgeSubscription` drains a `(topic, subscription)` receiver the same way (subscription names are only unique within their topic, so both are required); sidebar `R` on a Subscription child uses `TopicBackend.Subscribe` (native compound-key receiver), `p` uses the same call with `Acknowledge: false`, which takes a genuinely non-destructive `PeekMessages` path (not Nack-based) mirroring the queue-side `peek()` helper

### Broker-Specific Flags (per-message)

Each broker can register per-message flags via `BrokerSpec.ProduceFlags`/`ConsumeFlags` and read them back via `ProduceExtra`/`ConsumeExtra` into `opts.Extra map[string]string`:
- **Artemis**: `--anycast`/`--multicast` (routing-type override); `--broker-name` (Jolokia management)
- **Kafka**: `--partition`/`--offset` (consume: single-partition reads); key-aware balancer (Hash when key present)
- **MQTT**: `--qos 0|1|2`/`--retain` (produce); `--qos` (consume); `--queue-group` (persistent; shared subscription prefix for queue reads — distinct from the per-command `-g/--group` consumer group); `--mqtt-version 5|3` (persistent; default 5, env `MMC_MQTT_VERSION`)
- **AWS**: `--fifo`/`--message-group-id`/`--dedup-id` (produce); `--visibility-timeout` (consume)
- **Azure**: `--subscription` (consume: named subscription override)
- **Google**: `--subscription` (consume: named subscription override)
- **NATS**: `--stream` (JetStream stream name override, produce+consume)
- **IBM MQ**: `--model-queue`/`--dynamic-queue` (persistent; model queue and dynamic-name pattern for the temporary reply queue used by `request`, defaults SYSTEM.DEFAULT.MODEL.QUEUE / XMC.REPLY.*)

### Addressing Resolvers

Brokers with address conventions use `BrokerSpec.ResolveTarget` to map bare names to full addresses:
- **RabbitMQ**: AMQP 1.0 v2 addresses (`/queues/<to>`, `/exchanges/amq.topic/<to>`); `-e`/`-q` flags via `ExchangeRouting: true`
- **Pulsar**: `persistent://<tenant>/<namespace>/<to>` (with `--tenant`/`--namespace`/`--non-persistent`)
- **Redis**: `<prefix>:queue:<to>` / `<prefix>:topic:<to>` (with `--prefix`); full keys passthrough on `:`

The AI shell sidebar's `S`/`p`/`m`/`R`/publish actions call the adapters directly, so they resolve the listed name through the same resolver first (`aiTUIModel.sidebarTarget` in `cmd/aisidebaractions.go`): a bare name would silently hit a different Redis key, or on RabbitMQ publish to `amq.topic` instead of the selected exchange (`S` on an exchange ≙ `publish -e <exchange>`).

## Key Design Decisions

1. **Build-time selection**: Only one broker backend per binary reduces dependencies and binary size
2. **Unified CLI**: Same command structure regardless of broker backend
3. **Standard streams**: Uses stdin for input, stdout for data, stderr for metadata
4. **Auto-topology**: Artemis creates queues/topics on-the-fly; other brokers may require pre-declaration
5. **ANYCAST vs MULTICAST**: Artemis uses message metadata for routing (ANYCAST=queue, MULTICAST=topic)
6. **Lazy adapter creation**: Adapters connect only when a command runs, not at startup
7. **Shared CLI skeleton**: `cmd.BrokerSpec` + `cmd.NewRootCommand()` absorb the boilerplate; each entry file only declares broker-specific flags and adapter factories
8. **Standardised manage output**: `cmd.NewManageCommand()` provides consistent formatting across all brokers

## Module Structure

- `cmd/` - Generic command implementations using backend interfaces
  - `root.go` - `BrokerSpec` + `NewRootCommand` — shared CLI skeleton for all broker entry files
  - `manage.go` - `ManageSpec` + `NewManageCommand` — shared management subcommand builder
  - `command.go` - `WrapQueueCommand`/`WrapTopicCommand` adapter factories, thin wrappers over the generic `wrapCommand[T Closeable]`
  - `produce.go` - shared producer logic (flags, lines, NDJSON, count, rate) for send/publish
  - `flags.go` - shared flag helpers: dual number/duration time flags (`--timeout`, `--interval`, `--ttl`), kebab-case aliases (`--content-type`, etc.)
  - `send.go`, `receive.go`, `peek.go` - Queue commands
  - `request.go` - Request-reply command (send + wait for reply)
  - `reply.go` - Request-reply responder (consume requests, reply to each reply-to)
  - `move.go` - Move/redrive messages between queues on the same broker
  - `forward.go` - Continuous streaming relay on the same broker; defaults to queue↔queue, `--from-topic`/`--to-topic` cross into topics on dual-capable brokers (optional `-x`/`--command` shell command)
  - `bridge.go` - Cross-broker relay via subprocess NDJSON streaming (`--to '<target command>'`) with the `#xmc-ack` confirmation protocol and hand-back of unconfirmed records; defaults to a queue source, `--topic` selects a topic source on dual-capable brokers
  - `publish.go`, `subscribe.go` - Topic commands
  - `format.go` - `-F`/`--format` output templating shared by the read commands
  - `signal.go` - interrupt-aware context for long-running commands (reply, move, ping)
  - `stream.go` - streaming infra: timed/interruptible context (`--for`), throughput stats (`--stats`)
  - `ndjson.go` - lossless NDJSON record schema + `--ndjson` export/import helpers
  - `rate.go` - `--rate` producer throughput limiter
  - `ping.go` - broker connectivity health-check command (all brokers)
  - `shell.go` - interactive REPL with persistent connection, readline, Shift+TAB AI shell toggle
  - `pipeline.go` - pipeline parser/executor: split, classify, coalesce, wire, execute; alias expansion (`expandAlias`)
  - `reconnect.go` - `reconnectingQueue`/`reconnectingTopic` with exponential backoff
  - `ai.go` - AI shell session: spinner, API call, confirm-to-run, auto-fix on error (up to `maxFixAttempts`)
  - `aicmd.go` - standalone `ai` command entrypoint; captures `log` output during the TUI session and flushes it after exit
  - `aitui.go` - Bubble Tea model, `Update()`/`View()`, layout, styles
  - `aikeys.go` - key-event routing and UI-only concerns (autocomplete, copy, proposal rendering)
  - `aiconn.go` - connection probe and auto-reconnect state machine
  - `airun.go` - AI request/execution lifecycle (`startAIRequest`, `startExecution`, `/model`, `/effort`)
  - `aiproc.go` - background `--for` process management (dedicated adapter per process)
  - `aituisidebar.go` - sidebar rendering (layout planner, filter/sort/tree-view)
  - `aiclient.go` - `aiClient` interface + Anthropic/OpenAI-compat/Gemini implementations
  - `aiconfig.go` - YAML config loading (`xmcConfig` with `aliases` map), AI provider resolution
  - `aiprompt.go` - system prompt from cobra tree, command extraction
  - `aipaths.go` - `~/.xmc/` dir paths, per-binary file naming
- `broker/` - Broker abstraction layer and implementations
  - `amqpcommon/` - Shared AMQP 1.0 code (Artemis + RabbitMQ)
  - `artemis/` - Apache Artemis (AMQP 1.0) + Jolokia management
  - `kafka/` - Apache Kafka + admin client management
  - `ibmmq/` - IBM MQ
  - `mqtt/` - MQTT (MQTT 5 via eclipse/paho.golang by default with native metadata slots; legacy 3.1.1 via paho.mqtt.golang behind `--mqtt-version 3`; queue via shared subscriptions, topic pub/sub)
  - `nats/` - NATS / JetStream (JetStream WorkQueue for queues, core NATS for topics)
  - `pulsar/` - Apache Pulsar (persistent:// topics; Shared subscription for queues, Exclusive/Shared for topics)
  - `rabbitmq/` - RabbitMQ (AMQP 1.0) + Management API
  - `redis/` - Redis (Streams for queues and topics; consumer groups for competing consumers); blocking `XREAD`/`XREADGROUP` go through `blockingRead` (≤500 ms BLOCK slices) because go-redis never interrupts a blocking read on context cancellation — otherwise `--wait` (24 h) ignored Esc, process kill and shutdown
  - `gcppubsub/` - Google Cloud Pub/Sub (topics + subscriptions; shared subs for queues)
  - `awssqs/` - AWS SQS (queues) + SNS (topics via SNS→SQS fan-out)
  - `azuresb/` - Azure Service Bus (native queues + topics/subscriptions; native peek + TTL)
  - `backends/` - Common queue/topic interfaces, types, and shared helpers (naming, properties, timeout, errors, `ObjectNode`/`Metric` for generic broker objects); `SendOptions`/`PublishOptions`/`ReceiveOptions`/`SubscribeOptions` each have an `Extra map[string]string` for broker-specific flag values
  - `tlsutil/` - Shared TLS configuration builder (used by non-cloud brokers)
- `mcp/` - Hand-rolled (stdlib-only) MCP server exposing broker operations as tools for AI agents
  - `server.go` - JSON-RPC 2.0 core (initialize with version negotiation, ping, tools/list, tools/call with per-call panic recovery), stdio + stateless Streamable HTTP transports (`/healthz` probe)
  - `tools.go` - tool registry from `mcp.Deps` (per-broker factories + optional management hooks; credentials live in closures, never in tool params): send, request, peek (uses `BrowseBackend` cursor when available, like the CLI), receive, publish, consume, ping, manage_* (purge requires `confirm: true`)
  - `command.go` - `mcp.NewCommand` cobra subcommand, wired via `BrokerSpec.Extra` in every broker entry file
  - `message.go` - message JSON shape (mirrors the NDJSON record; binary payloads base64) + JSON-Schema builders
- `log/` - `Error`/`Verbose` helpers (verbose toggle). Both write to stderr — stdout carries message data only — and each message ends with exactly one newline, whether or not the format string has one
- `test/` - bats integration test files

See `docs/BROKERS.md` for protocol-specific differences and topology patterns.
