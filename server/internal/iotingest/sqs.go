package iotingest

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// SQS reads a queue that an AWS IoT rule writes device messages to.
type SQS struct {
	client      *sqs.Client
	queueURL    string
	maxMessages int32
	waitSeconds int32
	visibility  int32
}

// NewSQS builds the queue client. Credentials come from the usual AWS sources (the task or
// instance role in the cloud, the environment locally); none are configured here. Extra
// options are for tests (another endpoint, fixed credentials).
func NewSQS(ctx context.Context, cfg *config.Config, queueURL string, options ...func(*awsconfig.LoadOptions) error) (*SQS, error) {
	options = append([]func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.AWSRegion)}, options...)
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	return &SQS{
		client:      sqs.NewFromConfig(awsCfg),
		queueURL:    queueURL,
		maxMessages: int32(cfg.IoTSQSMaxMessages),
		waitSeconds: int32(cfg.IoTSQSWaitTime / time.Second),
		visibility:  int32(cfg.IoTSQSVisibility / time.Second),
	}, nil
}

// QueueSetup is what Check found out about the queue.
type QueueSetup struct {
	DeadLetterTargetARN string
	MaxReceiveCount     int
}

// Check makes sure the queue can be read and has a dead-letter queue, and is meant to run
// once before the worker starts.
//
// The worker leaves a message it cannot accept on the queue on purpose, for the queue's
// redrive policy to move aside after a few deliveries (see Worker.Handle). Without that
// policy such a message would come back for ever, so the server refuses to start the
// worker, as plantie's does. grace is how long a sample of an unowned device is kept
// waiting: every wait is one delivery, so it must fit into the deliveries the policy allows
// or waiting samples would end up among the dead letters.
func (q *SQS) Check(ctx context.Context, grace time.Duration) (QueueSetup, error) {
	out, err := q.client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl:       &q.queueURL,
		AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameRedrivePolicy},
	})
	if err != nil {
		return QueueSetup{}, fmt.Errorf("the queue %s cannot be read: %w", q.queueURL, err)
	}
	raw := out.Attributes[string(types.QueueAttributeNameRedrivePolicy)]
	if raw == "" {
		return QueueSetup{}, fmt.Errorf("the queue %s has no dead-letter queue (no RedrivePolicy): a message this server refuses would be delivered for ever", q.queueURL)
	}
	// maxReceiveCount is a number in some answers and a string in others.
	var policy struct {
		DeadLetterTargetARN string `json:"deadLetterTargetArn"`
		MaxReceiveCount     any    `json:"maxReceiveCount"`
	}
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return QueueSetup{}, fmt.Errorf("the queue's RedrivePolicy cannot be read: %w", err)
	}
	setup := QueueSetup{DeadLetterTargetARN: policy.DeadLetterTargetARN}
	switch v := policy.MaxReceiveCount.(type) {
	case float64:
		setup.MaxReceiveCount = int(v)
	case string:
		setup.MaxReceiveCount, _ = strconv.Atoi(v)
	}
	if setup.DeadLetterTargetARN == "" || setup.MaxReceiveCount < 1 {
		return setup, fmt.Errorf("the queue's RedrivePolicy names no dead-letter queue or no maxReceiveCount")
	}
	// A waiting sample is delivered once per visibility timeout until it is older than the
	// grace period, and the delivery that finds it too old deletes it.
	deliveries := int(grace/(time.Duration(q.visibility)*time.Second)) + 2
	if grace > 0 && deliveries > setup.MaxReceiveCount {
		return setup, fmt.Errorf("DEVICE_PREBIND_GRACE (%s) needs %d deliveries at a visibility timeout of %ds, but the queue moves a message aside after %d: raise the queue's maxReceiveCount or the timeout, or lower the grace period",
			grace, deliveries, q.visibility, setup.MaxReceiveCount)
	}
	return setup, nil
}

// Receive long-polls the queue.
func (q *SQS) Receive(ctx context.Context) ([]QueueMessage, error) {
	out, err := q.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl:            &q.queueURL,
		MaxNumberOfMessages: q.maxMessages,
		WaitTimeSeconds:     q.waitSeconds,
		VisibilityTimeout:   q.visibility,
	})
	if err != nil {
		return nil, err
	}
	messages := make([]QueueMessage, 0, len(out.Messages))
	for _, m := range out.Messages {
		qm := QueueMessage{}
		if m.MessageId != nil {
			qm.ID = *m.MessageId
		}
		if m.Body != nil {
			qm.Body = *m.Body
		}
		if m.ReceiptHandle != nil {
			qm.Receipt = *m.ReceiptHandle
		}
		messages = append(messages, qm)
	}
	return messages, nil
}

// Delete acknowledges a message.
func (q *SQS) Delete(ctx context.Context, m QueueMessage) error {
	_, err := q.client.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: &q.queueURL, ReceiptHandle: &m.Receipt})
	return err
}
