// Package awsiot reaches the monitors through the data endpoint of AWS IoT Core: it
// publishes MQTT messages and reads and writes named device shadows. It is the production
// implementation of display.Link.
package awsiot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iotdataplane"
	"github.com/aws/aws-sdk-go-v2/service/iotdataplane/types"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// Link implements display.Link.
type Link struct {
	client *iotdataplane.Client
}

var _ display.Link = (*Link)(nil)

// New builds the client for the account's data endpoint (AWS_IOT_DATA_ENDPOINT, the "ats"
// endpoint of the account). Credentials come from the usual AWS sources (the task or
// instance role in the cloud); none are configured here. Extra options are for tests.
func New(ctx context.Context, cfg *config.Config, options ...func(*awsconfig.LoadOptions) error) (*Link, error) {
	endpoint := cfg.IoTDataEndpoint
	if endpoint == "" {
		return nil, errors.New("AWS_IOT_DATA_ENDPOINT is not set")
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	// One attempt per call: the callers have their own, slower retries, and a display
	// message sent twice in quick succession is worse than one sent a minute late.
	options = append([]func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(cfg.AWSRegion), awsconfig.WithRetryMaxAttempts(1),
	}, options...)
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	client := iotdataplane.NewFromConfig(awsCfg, func(o *iotdataplane.Options) {
		o.BaseEndpoint = aws.String(endpoint)
	})
	return &Link{client: client}, nil
}

// Publish implements display.Link: QoS 1, not retained.
func (l *Link) Publish(ctx context.Context, topic string, payload []byte) error {
	if err := checkTopic(topic); err != nil {
		return err
	}
	_, err := l.client.Publish(ctx, &iotdataplane.PublishInput{Topic: &topic, Qos: 1, Retain: false, Payload: payload})
	return err
}

// checkTopic refuses what must never be published to: a filter, or a reserved topic.
func checkTopic(topic string) error {
	switch {
	case topic == "" || strings.HasPrefix(topic, "/") || strings.HasSuffix(topic, "/"):
		return errors.New("an MQTT topic must not be empty or start or end with a slash")
	case strings.ContainsAny(topic, "+#"):
		return errors.New("an MQTT topic to publish on must not contain wildcards")
	case strings.HasPrefix(topic, "$"):
		return errors.New("reserved MQTT topics are not published to")
	case len(topic) > 256:
		return errors.New("an MQTT topic must not be longer than 256 bytes")
	}
	return nil
}

// Shadow implements display.Link.
func (l *Link) Shadow(ctx context.Context, thing, name string) (display.ShadowDocument, error) {
	out, err := l.client.GetThingShadow(ctx, &iotdataplane.GetThingShadowInput{ThingName: &thing, ShadowName: &name})
	var missing *types.ResourceNotFoundException
	if errors.As(err, &missing) {
		return display.ShadowDocument{}, display.ErrNoShadow
	}
	if err != nil {
		return display.ShadowDocument{}, err
	}
	var doc struct {
		State struct {
			Desired  map[string]any `json:"desired"`
			Reported map[string]any `json:"reported"`
		} `json:"state"`
		Version *int64 `json:"version"`
	}
	if err := json.Unmarshal(out.Payload, &doc); err != nil || doc.Version == nil {
		return display.ShadowDocument{}, errors.New("the shadow document has no usable version")
	}
	return display.ShadowDocument{Version: *doc.Version, Desired: doc.State.Desired, Reported: doc.State.Reported}, nil
}

// UpdateShadow implements display.Link.
func (l *Link) UpdateShadow(ctx context.Context, thing, name string, state json.RawMessage, version int64) error {
	update := map[string]any{"state": state}
	if version != 0 {
		update["version"] = version
	}
	payload, err := json.Marshal(update)
	if err != nil {
		return err
	}
	_, err = l.client.UpdateThingShadow(ctx, &iotdataplane.UpdateThingShadowInput{ThingName: &thing, ShadowName: &name, Payload: payload})
	var conflict *types.ConflictException
	if errors.As(err, &conflict) {
		return display.ErrShadowConflict
	}
	return err
}
