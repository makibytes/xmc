package cmd

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"time"

	"github.com/makibytes/xmc/broker/backends"
	"github.com/makibytes/xmc/log"
	"github.com/spf13/cobra"
)

// registerProduceFlags adds the common flags shared by send and publish commands.
func registerProduceFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("content-type", "T", backends.DefaultContentType, "MIME type of message data")
	cmd.Flags().StringP("correlation-id", "C", "", "Correlation ID for request/response")
	cmd.Flags().StringP("message-id", "I", "", "Message ID")
	cmd.Flags().IntP("priority", "Y", backends.DefaultPriority, "Priority of the message (0-9)")
	cmd.Flags().BoolP("persistent", "d", false, "Make message persistent")
	cmd.Flags().StringP("reply-to", "R", "", "Reply to address for request/response")
	cmd.Flags().String("subject", "", "Message subject / type (AMQP subject, Azure Service Bus Subject; ignored by other brokers)")
	cmd.Flags().StringSliceP("property", "P", []string{}, "Message properties in key=value format")
	cmd.Flags().StringP("key", "K", "", "Message key: partitioning (Kafka, Pulsar), ordering (Google, AWS FIFO)")
	cmd.Flags().IntP("count", "n", 1, "Number of times to send/publish the message")
	cmd.Flags().VarP(newDurationValue(0, time.Millisecond), "ttl", "E", "Message time-to-live (e.g. \"5s\", \"1m\"; 0 = no expiry)")
	cmd.Flags().BoolP("lines", "l", false, "Read stdin line by line, send each line as a separate message")
	cmd.Flags().Bool("ndjson", false, "Read newline-delimited JSON records from stdin (lossless import)")
	cmd.Flags().Float64("rate", 0, "Throttle to at most this many messages per second (0 = unlimited)")
	cmd.Flags().SetNormalizeFunc(aliasNormalize)
}

// produceFlags holds the parsed flag values common to both send and publish.
type produceFlags struct {
	contentType   string
	correlationID string
	messageID     string
	replyTo       string
	subject       string
	priority      int
	persistent    bool
	key           string
	count         int
	ttl           int64
	lines         bool
	ndjson        bool
	properties    map[string]any
	limiter       *rateLimiter

	// ack, when set (a bridge started this command and asked for it), receives
	// one confirmation line per stored NDJSON record, see bridgeAckEnv.
	ack io.Writer

	// set records which metadata flags the user passed explicitly. With
	// --ndjson an unset flag must not override a record's own value, and a
	// flag's built-in default (e.g. -Y 4, -T text/plain) must not be invented
	// onto a record that deliberately carries none.
	set struct {
		contentType, correlationID, replyTo, subject, priority bool
	}
}

func parseProduceFlags(cmd *cobra.Command) (produceFlags, error) {
	contenttype, _ := cmd.Flags().GetString("content-type")
	correlationid, _ := cmd.Flags().GetString("correlation-id")
	messageid, _ := cmd.Flags().GetString("message-id")
	priority, _ := cmd.Flags().GetInt("priority")
	persistent, _ := cmd.Flags().GetBool("persistent")
	replyto, _ := cmd.Flags().GetString("reply-to")
	subject, _ := cmd.Flags().GetString("subject")
	key, _ := cmd.Flags().GetString("key")
	count, _ := cmd.Flags().GetInt("count")
	ttl := getDuration(cmd, "ttl").Milliseconds()
	lines, _ := cmd.Flags().GetBool("lines")
	ndjson, _ := cmd.Flags().GetBool("ndjson")
	rate, _ := cmd.Flags().GetFloat64("rate")

	properties, err := parsePropertiesFlag(cmd.Flags())
	if err != nil {
		return produceFlags{}, err
	}

	pf := produceFlags{
		contentType:   contenttype,
		correlationID: correlationid,
		messageID:     messageid,
		replyTo:       replyto,
		subject:       subject,
		priority:      priority,
		persistent:    persistent,
		key:           key,
		count:         count,
		ttl:           ttl,
		lines:         lines,
		ndjson:        ndjson,
		properties:    properties,
		limiter:       newRateLimiter(rate),
	}
	pf.set.contentType = cmd.Flags().Changed("content-type")
	pf.set.correlationID = cmd.Flags().Changed("correlation-id")
	pf.set.replyTo = cmd.Flags().Changed("reply-to")
	pf.set.subject = cmd.Flags().Changed("subject")
	pf.set.priority = cmd.Flags().Changed("priority")
	if pf.ndjson && os.Getenv(bridgeAckEnv) == "1" {
		pf.ack = cmd.OutOrStdout()
	}
	return pf, nil
}

// recordSendOptions builds the queue send options for one imported NDJSON
// record. The record's own metadata wins; an explicitly passed flag fills the
// gaps (the rule --key and --ttl always followed), so a bridge target such as
// 'send q -d -P env=prod -Y 7' still applies those flags to relayed messages.
// extra carries the broker-specific flags (--qos, --fifo, ...), which are not
// part of the record.
func (pf produceFlags) recordSendOptions(queue string, rec messageRecord, extra map[string]string) (backends.SendOptions, error) {
	msg, err := pf.mergedMessage(rec)
	if err != nil {
		return backends.SendOptions{}, err
	}
	opts := msg.SendOptions(queue)
	opts.Extra = extra
	return opts, nil
}

// recordPublishOptions is recordSendOptions for topics.
func (pf produceFlags) recordPublishOptions(topic string, rec messageRecord, extra map[string]string) (backends.PublishOptions, error) {
	msg, err := pf.mergedMessage(rec)
	if err != nil {
		return backends.PublishOptions{}, err
	}
	opts := msg.PublishOptions(topic)
	opts.Extra = extra
	return opts, nil
}

// mergedMessage converts rec to a Message and applies the explicit flags as
// fallbacks. -I/--message-id is deliberately not a fallback: one ID for a whole
// batch of imported records would make every message a duplicate.
func (pf produceFlags) mergedMessage(rec messageRecord) (*backends.Message, error) {
	msg, err := rec.message()
	if err != nil {
		return nil, err
	}
	msg.Key = pf.resolveKey(rec.Key)
	if msg.TTL <= 0 {
		msg.TTL = pf.ttl
	}
	if pf.set.contentType && msg.ContentType == "" {
		msg.ContentType = pf.contentType
	}
	if pf.set.correlationID && msg.CorrelationID == "" {
		msg.CorrelationID = pf.correlationID
	}
	if pf.set.replyTo && msg.ReplyTo == "" {
		msg.ReplyTo = pf.replyTo
	}
	if pf.set.subject && msg.Subject == "" {
		msg.Subject = pf.subject
	}
	if pf.set.priority && msg.Priority == nil {
		p := pf.priority
		msg.Priority = &p
	}
	msg.Persistent = msg.Persistent || pf.persistent
	// Flag properties sit underneath the record's own.
	if len(pf.properties) > 0 {
		merged := make(map[string]any, len(pf.properties)+len(msg.Properties))
		maps.Copy(merged, pf.properties)
		maps.Copy(merged, msg.Properties)
		msg.Properties = merged
	}
	return msg, nil
}

// resolveKey returns recordKey (an NDJSON record's own key) when set, falling
// back to the --key flag otherwise — the shared --ndjson key-fallback rule
// used identically by send and publish.
func (pf produceFlags) resolveKey(recordKey string) string {
	return cmp.Or(recordKey, pf.key)
}

// sendAck writes one confirmation line of the bridge protocol: the number of
// records stored so far. A no-op unless a bridge asked for confirmations.
func (pf produceFlags) sendAck(stored int) {
	if pf.ack != nil {
		_, _ = fmt.Fprintf(pf.ack, "%s%d\n", bridgeAckPrefix, stored)
	}
}

// emitter is a function that sends a single message payload to the broker.
type emitter func(ctx context.Context, data []byte) error

// emitterFromRecord is a function that sends a pre-parsed NDJSON record to the
// broker, preserving its full metadata.
type emitterFromRecord func(ctx context.Context, rec messageRecord) error

// runProduce drives the produce loop shared by send and publish:
// NDJSON import, line-delimited mode, or a counted send of a single payload.
// The input reader is used for stdin-based modes (lines, ndjson, pipe).
func runProduce(ctx context.Context, input io.Reader, args []string, pf produceFlags,
	emit emitter, emitRecord emitterFromRecord, verb string,
) error {
	if pf.ndjson {
		// Under a bridge: say hello first (it waits for it before it reads a
		// single message from the source), then confirm every record the broker
		// accepted, cumulatively, so a failure leaves the bridge knowing exactly
		// which records it must hand back instead of losing them.
		pf.sendAck(0)
		stored := 0
		sent, err := forEachRecord(input, func(rec messageRecord) error {
			if err := pf.limiter.wait(ctx); err != nil {
				return err
			}
			if err := emitRecord(ctx, rec); err != nil {
				return err
			}
			stored++
			pf.sendAck(stored)
			return nil
		})
		if err != nil {
			return err
		}
		log.Verbose("%s %d messages", verb, sent)
		return nil
	}

	if pf.lines {
		sent, err := forEachInputLine(input, func(line string) error {
			if err := pf.limiter.wait(ctx); err != nil {
				return err
			}
			return emit(ctx, []byte(line))
		})
		if err != nil {
			return err
		}
		log.Verbose("%s %d messages", verb, sent)
		return nil
	}

	data, err := readCommandMessage(args, input)
	if err != nil {
		return err
	}

	for i := 0; i < pf.count; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := pf.limiter.wait(ctx); err != nil {
			return err
		}
		if err := emit(ctx, data); err != nil {
			return err
		}
		if pf.count > 1 {
			log.Verbose("%s message %d/%d", verb, i+1, pf.count)
		}
	}

	return nil
}
