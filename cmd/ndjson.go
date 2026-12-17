package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/makibytes/xmc/broker/backends"
)

// messageRecord is the lossless, round-trippable representation of a message
// used by the NDJSON (newline-delimited JSON) export/import feature. One record
// is emitted per line by `receive`/`peek`/`subscribe --ndjson` and consumed per
// line by `send`/`publish --ndjson`, enabling queue backup, restore, migration
// between brokers, and offline processing.
//
// Payloads that are valid UTF-8 are stored as a plain string in Data; binary
// payloads are base64-encoded into DataBase64 so the JSON stays well-formed and
// the bytes survive a round-trip exactly.
type messageRecord struct {
	Data          string `json:"data,omitempty"`
	DataBase64    string `json:"dataBase64,omitempty"`
	Key           string `json:"key,omitempty"`
	MessageID     string `json:"messageId,omitempty"`
	CorrelationID string `json:"correlationId,omitempty"`
	ReplyTo       string `json:"replyTo,omitempty"`
	ContentType   string `json:"contentType,omitempty"`
	Subject       string `json:"subject,omitempty"`
	// Priority is a pointer so "the source has no priority" (omitted) stays
	// distinguishable from a real priority 0 (the lowest level).
	Priority   *int `json:"priority,omitempty"`
	Persistent bool `json:"persistent,omitempty"`
	// TTLMs is the remaining time-to-live in milliseconds at export time, so a
	// relayed message keeps its original deadline. TimestampMs is the origin
	// creation time (Unix milliseconds).
	TTLMs       int64          `json:"ttlMs,omitempty"`
	TimestampMs int64          `json:"timestampMs,omitempty"`
	Properties  map[string]any `json:"properties,omitempty"`

	// InternalMetadata carries broker-specific display fields (Kafka
	// partition/offset, IBM MQ MQMD fields, ...) when requested — see
	// recordForDisplay in message_schema.go. newMessageRecord (the NDJSON
	// export path) never sets this: it isn't portable across brokers, so it
	// has no place in a lossless, broker-neutral export/import record.
	InternalMetadata map[string]any `json:"internalMetadata,omitempty"`
}

// newMessageRecord captures a received message as a lossless record.
// includePayload controls whether Data/DataBase64 are populated at all — the
// UTF-8 validity scan and base64 encoding are real work for a large payload,
// so callers that don't want the payload (the AI shell's metadata view, via
// recordForDisplay in message_schema.go) skip it rather than doing the
// conversion and discarding the result.
func newMessageRecord(m *backends.Message, includePayload bool) messageRecord {
	rec := messageRecord{
		Key:           m.Key,
		MessageID:     m.MessageID,
		CorrelationID: m.CorrelationID,
		ReplyTo:       m.ReplyTo,
		ContentType:   m.ContentType,
		Subject:       m.Subject,
		Priority:      m.Priority,
		Persistent:    m.Persistent,
		TTLMs:         m.TTL,
		Properties:    pruneMap(m.Properties),
	}
	if !m.Timestamp.IsZero() {
		rec.TimestampMs = m.Timestamp.UnixMilli()
	}
	if includePayload {
		if utf8.Valid(m.Data) {
			rec.Data = string(m.Data)
		} else {
			rec.DataBase64 = base64.StdEncoding.EncodeToString(m.Data)
		}
	}
	return rec
}

// payload reconstructs the raw message bytes from a record, decoding base64 when
// the binary form was used.
func (r messageRecord) payload() ([]byte, error) {
	if r.DataBase64 != "" {
		data, err := base64.StdEncoding.DecodeString(r.DataBase64)
		if err != nil {
			return nil, fmt.Errorf("decode base64 payload: %w", err)
		}
		return data, nil
	}
	return []byte(r.Data), nil
}

// message converts a record back into the canonical Message, the inverse of
// newMessageRecord. Import goes through Message.SendOptions/PublishOptions, so
// send, publish, forward and move share one field-by-field conversion.
func (r messageRecord) message() (*backends.Message, error) {
	data, err := r.payload()
	if err != nil {
		return nil, err
	}
	m := &backends.Message{
		Data:          data,
		Properties:    r.Properties,
		MessageID:     r.MessageID,
		CorrelationID: r.CorrelationID,
		ReplyTo:       r.ReplyTo,
		ContentType:   r.ContentType,
		Subject:       r.Subject,
		Priority:      r.Priority,
		Persistent:    r.Persistent,
		Key:           r.Key,
		TTL:           r.TTLMs,
	}
	if r.TimestampMs > 0 {
		m.Timestamp = time.UnixMilli(r.TimestampMs)
	}
	return m, nil
}

// displayMessageNDJSON writes a single message as one NDJSON record line. A
// trailing newline is always written so records remain line-delimited
// regardless of whether stdout is a terminal.
func displayMessageNDJSON(w io.Writer, message *backends.Message) error {
	data, err := json.Marshal(newMessageRecord(message, true))
	if err != nil {
		return fmt.Errorf("failed to marshal message record: %w", err)
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// forEachRecord scans NDJSON records from r, invoking visit for each. Blank
// lines are skipped so files can be concatenated freely. The scan buffer is
// enlarged to tolerate large (e.g. base64) payloads on a single line.
func forEachRecord(r io.Reader, visit func(messageRecord) error) (int, error) {
	scanner := newLineScanner(r)

	processed := 0
	for scanner.Scan() {
		// scanner.Bytes() is only valid until the next Scan() call, but
		// The JSON decoder copies any string/[]byte data it retains into rec's
		// fields, so passing it directly (instead of copying via Text() then
		// []byte(line)) is safe and avoids two full-payload copies per record.
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		rec, err := decodeRecord(line)
		if err != nil {
			return processed, fmt.Errorf("parse record on line %d: %w", processed+1, err)
		}
		rec.Properties = pruneMap(rec.Properties)
		if err := visit(rec); err != nil {
			return processed, err
		}
		processed++
	}
	if err := scanner.Err(); err != nil {
		return processed, fmt.Errorf("error reading input: %w", err)
	}
	return processed, nil
}

// decodeRecord parses one NDJSON line. Numbers inside the free-form properties
// are decoded as json.Number and then normalised (normalizeNumbers) instead of
// the default float64: float64 would turn an integer property into a double on
// typed brokers and, on header brokers that stringify with %v, 1000000 into
// "1e+06".
func decodeRecord(line []byte) (messageRecord, error) {
	var rec messageRecord
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&rec); err != nil {
		return messageRecord{}, err
	}
	if dec.More() {
		return messageRecord{}, fmt.Errorf("unexpected data after the JSON record")
	}
	if len(rec.Properties) > 0 {
		rec.Properties = normalizeNumbers(rec.Properties).(map[string]any)
	}
	return rec, nil
}

// normalizeNumbers replaces every json.Number inside v (recursing through
// maps and slices) by int64, uint64 or float64, keeping integers integral.
func normalizeNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if u, err := strconv.ParseUint(string(t), 10, 64); err == nil {
			return u
		}
		f, err := t.Float64()
		if err != nil {
			return string(t)
		}
		return f
	case map[string]any:
		for k, e := range t {
			t[k] = normalizeNumbers(e)
		}
		return t
	case []any:
		for i, e := range t {
			t[i] = normalizeNumbers(e)
		}
		return t
	}
	return v
}
