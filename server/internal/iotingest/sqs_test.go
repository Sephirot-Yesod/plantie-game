package iotingest

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// fakeSQS answers the three calls the worker makes, in the protocol the AWS SDK speaks to
// SQS (JSON with the operation named in X-Amz-Target). It records what it was asked.
type fakeSQS struct {
	mu       sync.Mutex
	requests map[string][]map[string]any
	answer   map[string]func(request map[string]any) (status int, body any)
}

func (f *fakeSQS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	operation := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "AmazonSQS.")
	raw, _ := io.ReadAll(r.Body)
	var request map[string]any
	_ = json.Unmarshal(raw, &request)
	f.mu.Lock()
	f.requests[operation] = append(f.requests[operation], request)
	answer := f.answer[operation]
	f.mu.Unlock()

	status, body := http.StatusBadRequest, any(map[string]any{"__type": "com.amazonaws.sqs#UnsupportedOperation", "message": operation})
	if answer != nil {
		status, body = answer(request)
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeSQS) last(operation string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.requests[operation]); n > 0 {
		return f.requests[operation][n-1]
	}
	return nil
}

func newFakeQueue(t *testing.T) (*fakeSQS, *SQS) {
	t.Helper()
	fake := &fakeSQS{requests: map[string][]map[string]any{}, answer: map[string]func(map[string]any) (int, any){}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	cfg := &config.Config{
		AWSRegion: "eu-central-1", IoTQueueURL: server.URL + "/123456789012/plantie-test-telemetry",
		IoTSQSMaxMessages: 10, IoTSQSWaitTime: 20 * time.Second, IoTSQSVisibility: 180 * time.Second,
	}
	queue, err := NewSQS(context.Background(), cfg, cfg.IoTQueueURL,
		awsconfig.WithBaseEndpoint(server.URL),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
		awsconfig.WithRetryMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	return fake, queue
}

func redrive(policy string) func(map[string]any) (int, any) {
	return func(map[string]any) (int, any) {
		attributes := map[string]string{}
		if policy != "" {
			attributes["RedrivePolicy"] = policy
		}
		return http.StatusOK, map[string]any{"Attributes": attributes}
	}
}

func TestSQSQueueIsReadAndAcknowledged(t *testing.T) {
	fake, queue := newFakeQueue(t)
	ctx := context.Background()
	md5hex := func(s string) string { sum := md5.Sum([]byte(s)); return hex.EncodeToString(sum[:]) }

	fake.answer["ReceiveMessage"] = func(map[string]any) (int, any) {
		return http.StatusOK, map[string]any{"Messages": []map[string]any{
			{"MessageId": "m-1", "ReceiptHandle": "receipt-1", "Body": single, "MD5OfBody": md5hex(single)},
			{"MessageId": "m-2", "ReceiptHandle": "receipt-2", "Body": "not json", "MD5OfBody": md5hex("not json")},
		}}
	}
	messages, err := queue.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0] != (QueueMessage{ID: "m-1", Body: single, Receipt: "receipt-1"}) || messages[1].Body != "not json" {
		t.Fatalf("messages = %+v", messages)
	}
	// Long polling with the configured batch size and visibility timeout, on the configured queue.
	asked := fake.last("ReceiveMessage")
	if !strings.HasSuffix(asked["QueueUrl"].(string), "/123456789012/plantie-test-telemetry") ||
		asked["MaxNumberOfMessages"] != float64(10) || asked["WaitTimeSeconds"] != float64(20) || asked["VisibilityTimeout"] != float64(180) {
		t.Errorf("ReceiveMessage was asked for %v", asked)
	}
	// What the queue hands out is what the parser gets.
	if msg, err := Parse([]byte(messages[0].Body), limits()); err != nil || msg.DeviceID != "sensor-001" {
		t.Errorf("the first message does not parse: %v", err)
	}

	fake.answer["DeleteMessage"] = func(map[string]any) (int, any) { return http.StatusOK, map[string]any{} }
	if err := queue.Delete(ctx, messages[0]); err != nil {
		t.Fatal(err)
	}
	if deleted := fake.last("DeleteMessage"); deleted["ReceiptHandle"] != "receipt-1" {
		t.Errorf("DeleteMessage was asked for %v", deleted)
	}

	// An empty poll is not an error; a refusal by the queue is.
	fake.answer["ReceiveMessage"] = func(map[string]any) (int, any) { return http.StatusOK, map[string]any{} }
	if messages, err := queue.Receive(ctx); err != nil || len(messages) != 0 {
		t.Errorf("empty poll: %v, %v", messages, err)
	}
	fake.answer["ReceiveMessage"] = func(map[string]any) (int, any) {
		return http.StatusBadRequest, map[string]any{"__type": "com.amazonaws.sqs#QueueDoesNotExist", "message": "The specified queue does not exist."}
	}
	if _, err := queue.Receive(ctx); err == nil {
		t.Error("a queue that does not exist gave no error")
	}
}

// The worker leaves messages it refuses to the queue's dead-letter policy, so it must not
// start on a queue that has none.
func TestQueueCheckBeforeTheWorkerStarts(t *testing.T) {
	fake, queue := newFakeQueue(t)
	ctx := context.Background()
	const dlq = `"deadLetterTargetArn":"arn:aws:sqs:eu-central-1:123456789012:plantie-test-telemetry-dlq"`

	fake.answer["GetQueueAttributes"] = redrive(`{` + dlq + `,"maxReceiveCount":5}`)
	setup, err := queue.Check(ctx, 10*time.Minute)
	if err != nil || setup.MaxReceiveCount != 5 || !strings.HasSuffix(setup.DeadLetterTargetARN, "-dlq") {
		t.Fatalf("a queue set up as plantie's: %+v, %v", setup, err)
	}
	if names, _ := fake.last("GetQueueAttributes")["AttributeNames"].([]any); len(names) != 1 || names[0] != "RedrivePolicy" {
		t.Errorf("GetQueueAttributes was asked for %v", fake.last("GetQueueAttributes"))
	}
	// AWS writes the count as a string in some answers.
	fake.answer["GetQueueAttributes"] = redrive(`{` + dlq + `,"maxReceiveCount":"5"}`)
	if setup, err := queue.Check(ctx, 10*time.Minute); err != nil || setup.MaxReceiveCount != 5 {
		t.Errorf("maxReceiveCount as a string: %+v, %v", setup, err)
	}

	for name, c := range map[string]struct {
		policy string
		grace  time.Duration
		want   string
	}{
		"no dead-letter queue":                   {"", 10 * time.Minute, "no dead-letter queue"},
		"a policy without a target":              {`{"maxReceiveCount":5}`, 10 * time.Minute, "names no dead-letter queue"},
		"a policy that is not JSON":              {`deadLetterTargetArn=x`, 10 * time.Minute, "cannot be read"},
		"too few deliveries for waiting samples": {`{` + dlq + `,"maxReceiveCount":3}`, 10 * time.Minute, "DEVICE_PREBIND_GRACE"},
	} {
		fake.answer["GetQueueAttributes"] = redrive(c.policy)
		if _, err := queue.Check(ctx, c.grace); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error mentioning %q", name, err, c.want)
		}
	}
	// Without the waiting period, three deliveries are plenty.
	fake.answer["GetQueueAttributes"] = redrive(`{` + dlq + `,"maxReceiveCount":3}`)
	if _, err := queue.Check(ctx, 0); err != nil {
		t.Errorf("no grace period, maxReceiveCount 3: %v", err)
	}
	fake.answer["GetQueueAttributes"] = func(map[string]any) (int, any) {
		return http.StatusForbidden, map[string]any{"__type": "com.amazonaws.sqs#AccessDeniedException", "message": "not allowed"}
	}
	if _, err := queue.Check(ctx, 10*time.Minute); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("a queue this server may not read: %v", err)
	}
}
