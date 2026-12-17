//go:build ibmmq

package ibmmq

import (
	"fmt"

	"github.com/ibm-messaging/mq-golang/v5/ibmmq"
	"github.com/makibytes/xmc/broker/backends"
	"github.com/makibytes/xmc/log"
)

// SendMessage sends a message to an IBM MQ queue
func SendMessage(qMgr ibmmq.MQQueueManager, args SendArguments) error {
	// Open queue for output
	mqod := ibmmq.NewMQOD()
	mqod.ObjectType = ibmmq.MQOT_Q
	mqod.ObjectName = args.Queue

	openOptions := ibmmq.MQOO_OUTPUT | ibmmq.MQOO_FAIL_IF_QUIESCING

	log.Verbose("📤 opening queue %s for sending...", args.Queue)
	qObject, err := qMgr.Open(mqod, openOptions)
	if err != nil {
		return fmt.Errorf("failed to open queue: %w", err)
	}
	defer qObject.Close(0)

	// Create message descriptor
	pmo := ibmmq.NewMQPMO()
	pmo.Options = ibmmq.MQPMO_NO_SYNCPOINT

	md := ibmmq.NewMQMD()
	md.Format = ibmmq.MQFMT_STRING

	// Set message properties. The MQMD ID fields are 24 bytes; a longer ID (UUIDs,
	// JMS IDs, back-filled IDs relayed from other brokers) is shortened there and
	// the full value additionally travels as a message property, which the
	// receiving side prefers (see convertMQMDToBackendMessage). Rejecting the
	// message instead would abort every relay of such IDs.
	msgID, msgIDSpilled := fitMQID(args.MessageID)
	copy(md.MsgId[:], []byte(msgID))
	corrID, corrIDSpilled := fitMQID(args.CorrelationID)
	copy(md.CorrelId[:], []byte(corrID))
	if args.ReplyTo != "" {
		md.ReplyToQ = args.ReplyTo
	}

	// Set priority (0-9, default 4)
	if args.Priority >= 0 && args.Priority <= 9 {
		md.Priority = int32(args.Priority)
	} else {
		md.Priority = 4
	}

	// Set TTL (MQMD.Expiry is in tenths of a second)
	if args.TTL > 0 {
		md.Expiry = int32(args.TTL / 100) // Convert ms to tenths of a second
		if md.Expiry < 1 {
			md.Expiry = 1 // minimum 0.1 seconds
		}
	}

	// Set persistence
	if args.Persistence > 0 {
		md.Persistence = int32(ibmmq.MQPER_PERSISTENT)
	} else {
		md.Persistence = int32(ibmmq.MQPER_NOT_PERSISTENT)
	}

	// Create a buffer for the message with properties
	buffer := args.Message

	// If we have properties (or a content type), we need to use message handle
	// (MQRFH2). MQMD has no dedicated content-type field, so content-type rides
	// along as a message-handle property under the same reserved key
	// (backends.PropContentType) header-based brokers (Kafka, Pulsar, Redis,
	// ...) use — extracted back out on receive in queue_adapter.go so it lands
	// on Message.ContentType rather than as an ordinary application property.
	if len(args.Properties) > 0 || args.ContentType != "" || msgIDSpilled || corrIDSpilled {
		log.Verbose("📦 adding %d properties to message...", len(args.Properties))

		// Create message handle for properties
		cmho := ibmmq.NewMQCMHO()
		msgHandle, err := qMgr.CrtMH(cmho)
		if err != nil {
			return fmt.Errorf("failed to create message handle: %w", err)
		}
		defer msgHandle.DltMH(ibmmq.NewMQDMHO())

		// Set properties using message handle
		smpo := ibmmq.NewMQSMPO()
		pd := ibmmq.NewMQPD()
		for key, value := range args.Properties {
			err = msgHandle.SetMP(smpo, key, pd, value)
			if err != nil {
				log.Verbose("⚠️  failed to set property %s: %v", key, err)
			}
		}
		if args.ContentType != "" {
			if err := msgHandle.SetMP(smpo, backends.PropContentType, pd, args.ContentType); err != nil {
				log.Verbose("⚠️  failed to set content-type: %v", err)
			}
		}
		if msgIDSpilled {
			if err := msgHandle.SetMP(smpo, backends.PropMessageID, pd, args.MessageID); err != nil {
				log.Verbose("⚠️  failed to set full message ID: %v", err)
			}
		}
		if corrIDSpilled {
			if err := msgHandle.SetMP(smpo, backends.PropCorrelationID, pd, args.CorrelationID); err != nil {
				log.Verbose("⚠️  failed to set full correlation ID: %v", err)
			}
		}

		// Use message handle in put options
		pmo.OriginalMsgHandle = msgHandle
	}

	// Put message
	log.Verbose("💌 sending message to queue %s...", args.Queue)
	err = qObject.Put(md, pmo, buffer)
	if err != nil {
		return fmt.Errorf("failed to put message: %w", err)
	}

	return nil
}
