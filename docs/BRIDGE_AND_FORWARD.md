# Forwarding & Bridging Messages

xmc offers three ways to relay messages. Pick the one that fits your scenario:

| | `forward` | `bridge` | `receive \| send` |
|---|---|---|---|
| **Form** | Single command | Single command | Two-stage pipeline |
| **Scope** | Same broker | Cross-broker | Same or cross-broker |
| **Metadata** | Always preserved (TTL, subject and timestamp included) | Always preserved (NDJSON) | Only with `--ndjson` on both sides |
| **Liveness** | Continuous (polls for new messages) | Continuous | Depends on flags (`-w`, `-n 0`) |
| **Transform** | `-x 'jq …'` per message, metadata kept | — | `\| jq \|` in pipeline (loses metadata) |
| **Recovery** | Consumed-but-unsent payload written to stdout | Consumed-but-unsent records written to stdout as NDJSON (re-import with `send --ndjson`) | — |
| **Topic-only brokers** | Forced topic↔topic (e.g. Kafka) | Forced topic source | Yes |
| **Cross-topology** (dual brokers) | `--from-topic`/`--to-topic` | `--topic` (source only; target follows `--to`) | Yes (mix flags freely) |

## When to Use What

### `forward` — same-broker relay

Continuously stream messages from one queue (or topic) to another on the **same broker**. Metadata is preserved by default — no `--ndjson` needed. Keeps polling as new messages arrive until interrupted, a `--for` window expires, or `--count` is reached.

Source and destination each default to a **queue**. On brokers that support both queues and topics, `--from-topic` and `--to-topic` select a topic endpoint instead — independently — so a relay can cross topologies (e.g. mirror a queue onto a topic) as well as stay within one. Topic-only brokers (Kafka) force both ends to topics and omit these flags.

```bash
# Mirror a queue (same broker)
forward orders orders-archive

# Redrive a DLQ with a transform
forward dlq orders -x 'jq ".status = \"retry\""'

# Kafka topic-to-topic (forced; no flags needed)
forward raw-events clean-events -x 'jq "del(.debug)"' --for 1h --stats

# Dual broker: mirror a queue onto a topic
amc forward orders orders-feed --to-topic

# Dual broker: drain a topic into a queue for durable processing
amc forward events events-queue --from-topic
```

### `bridge` — cross-broker relay

Stream messages to a **different broker** by spawning the target binary as a subprocess and piping NDJSON to its stdin. `--ndjson` is auto-appended to the target command. Works in the regular shell and AI Shell's command mode.

The source defaults to a **queue**; on brokers that also support topics, `--topic` reads it as a topic (subscribe) instead. The target's topology is simply whichever verb the `--to` command uses (`send` for a queue, `publish` for a topic) — so bridge already covers queue→topic and topic→queue, `--topic` only disambiguates the *source*.

```bash
# Artemis → Kafka
amc bridge orders --to 'kmc send orders-mirror'

# Kafka → RabbitMQ (topic to queue, time-bounded)
kmc bridge events --to 'rmc send events-archive' --for 1h --stats

# Redis → AWS SQS
redmc bridge tasks --to 'awsmc send tasks'

# Dual broker: topic source, cross-broker to a queue target
amc bridge events --topic --to 'kmc send events-archive'

# Dual broker: queue source, cross-broker to a topic target
amc bridge orders --to 'kmc publish orders-mirror'
```

### `receive | send --ndjson` — manual pipeline

The low-level building block. Useful for backup/restore to a file, ad-hoc composition with shell tools, or when you need full control over flags on both sides.

```bash
# Backup a queue to a file
amc receive orders -n 0 --ndjson > orders-backup.ndjson

# Restore from file
amc send orders --ndjson < orders-backup.ndjson

# Cross-broker with inline filtering
amc receive orders -n 0 --ndjson | jq 'select(.properties.region == "eu")' | rmc send eu-orders --ndjson
```

## NDJSON Record Format

Each line is a JSON object. Binary payloads use `dataBase64` instead of `data`.

```json
{"data":"Hello","key":"","messageId":"msg-001","correlationId":"batch-42","replyTo":"reply-q","contentType":"text/plain","subject":"orders.created","priority":4,"persistent":true,"ttlMs":30000,"timestampMs":1700000123456,"properties":{"region":"eu"}}
```

`priority` is only present when the source broker has a priority (Artemis, RabbitMQ, IBM MQ): a
record without it is imported with the default priority 4, a record with `"priority":0` really
is the lowest level. `ttlMs` is the *remaining* lifetime when the record was exported, so the
message keeps its original deadline however long the relay takes — as far as the source reports
it. Artemis and RabbitMQ do not age the AMQP header TTL (see `BROKERS.md`), so a message
produced with `send -E` there is relayed with its full original TTL.

### Field Fidelity

| Field | Round-trips? | Notes |
|---|---|---|
| Payload (text) | Yes | UTF-8 in `data` |
| Payload (binary) | Yes | Base64 in `dataBase64` |
| Application properties | Yes | `-P key=value`; integers stay integers |
| Message ID | Yes | `-I` / `--message-id` |
| Correlation ID | Yes | `-C` / `--correlation-id` |
| Reply-to | Yes | `-R` / `--reply-to`; it is an address on the *source* broker and is relayed verbatim |
| Content type | Yes | `-T` / `--content-type` |
| Subject | Yes | `--subject`; stored by AMQP brokers and Azure Service Bus, dropped elsewhere |
| Priority | Yes | `-Y` / `--priority` (0–9); Artemis, RabbitMQ, IBM MQ only |
| Persistent / durable | Yes | `-d` / `--persistent`; Artemis, RabbitMQ, IBM MQ only |
| Partition key | Yes | `-K` / `--key` (Kafka, Pulsar, Google, AWS FIFO, Artemis group-id, Redis) — on both `send`/`receive` (queue) and `publish`/`subscribe` (topic) |
| TTL / expiry | Yes | `-E` / `--ttl`; remaining lifetime, stored by AMQP, IBM MQ, Azure, MQTT 5, Kafka and Pulsar |
| Timestamp | Yes | Origin creation time; written by AMQP brokers and Pulsar only (never to Kafka, see `BROKERS.md`) |

### Flags on the target command

With `--ndjson` the **record wins and an explicitly passed flag fills the gaps**: in
`bridge … --to 'amc send q -d -Y 7 -P env=prod'` the `-d`, `-Y` and `-P` apply to every
relayed record that carries no value of its own (`-d` always applies, `-P` is merged
underneath the record's properties). A flag's built-in default (`-Y 4`, `-T text/plain`) is
never stamped onto a record, and `-I` is ignored for imports (one ID for a whole batch would
make every message a duplicate). Broker-specific flags such as `--qos`, `--fifo` or
`--message-group-id` apply to every record.

### Delivery guarantee

`bridge` is an at-most-once hand-off: a message is acknowledged at the source before the
target has stored it. If the target fails, the bridge stops, exits with an error carrying the
target's exit status, and prints the records it still held to stdout as NDJSON so they can be
re-imported. Records that were already written into the pipe when the target died cannot be
recovered, whether the target had read them or not — a target that fails at startup (wrong
credentials, unreachable broker) therefore loses what the bridge read from the source in the
meantime, at most about one pipe buffer (64 KiB) of records. Check the target first with
`<target binary> ping`, and for a one-off migration prefer `--for`/`-n` runs you can verify.

### Broker-Specific Caveats

- **MQTT 5** (default): application properties, message ID, correlation ID,
  reply-to, content type and TTL round-trip through their native property mappings.
  Legacy MQTT 3.1.1 mode (`--mqtt-version 3`) cannot carry this metadata, so
  `send` and `publish` reject metadata-bearing NDJSON records.
- **NATS**: no application properties with invalid header names (spaces, `:` and a few
  separators) — such properties are skipped with a notice in verbose mode instead of failing the send.
- **IBM MQ**: message and correlation IDs are limited to 24 bytes in `MQMD`; a longer ID is
  cut there and carried in full as a property, so it round-trips between xmc instances.
- **AWS SQS/SNS**: at most 10 message attributes, with restricted names. When the properties
  do not fit, they are packed into one `xmc-properties` JSON attribute (restored on receive).
  Bodies that are not valid SQS text are sent base64-encoded with `JMS_SQSMessageType=byte`
  (the Amazon SQS JMS library's own convention).
- **Message IDs** are preserved, not regenerated. The target broker receives the original ID.
- **Property types**: numbers keep their integer/float nature through NDJSON, but brokers whose
  wire format only has strings (Kafka, Pulsar, NATS, Redis, Google, AWS, MQTT) store them as text.
