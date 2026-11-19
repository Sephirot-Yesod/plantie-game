package iotingest

import (
	"context"
	"fmt"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// SQS reads the queue that the AWS IoT rule writes device messages to.
type SQS struct {
	client      *sqs.Client
	queueURL    string
	maxMessages int32
	waitSeconds int32
	visibility  int32
}

// NewSQS builds the queue client. Credentials come from the usual AWS sources (the
// task or instance role in the cloud, the environment locally); none are configured here.
func NewSQS(ctx context.Context, cfg *config.Config) (*SQS, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.AWSRegion))
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	return &SQS{
		client:      sqs.NewFromConfig(awsCfg),
		queueURL:    cfg.IoTQueueURL,
		maxMessages: int32(cfg.IoTSQSMaxMessages),
		waitSeconds: int32(cfg.IoTSQSWaitTime / time.Second),
		visibility:  int32(cfg.IoTSQSVisibility / time.Second),
	}, nil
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
