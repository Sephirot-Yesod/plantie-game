package display

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/mood"
)

// The formats below are plantie's, field for field: the same firmware reads them.

// Schema names.
const (
	SchemaDisplay       = "t5.display.v1"        // the message to a monitor that is plugged in
	SchemaDisplayAck    = "t5.display-ack.v1"    // its acknowledgement
	SchemaDisplayShadow = "t5.display-shadow.v1" // the document a monitor on battery reads
)

// Command is the display message published on <prefix>/display/<device id>.
type Command struct {
	SchemaVersion string `json:"schema_version"`
	Type          string `json:"type"`
	DeviceID      string `json:"device_id"`
	// BindingEpoch and Revision together name the command. The epoch is renewed when
	// another face is attached, the revision goes up when the face is to show something
	// else; the monitor acknowledges with both.
	BindingEpoch string `json:"binding_epoch"`
	Revision     int64  `json:"revision"`
	SubDeviceID  string `json:"sub_device_id"` // the face the command is for
	Emoji        string `json:"emoji"`         // a status code, e.g. "thirsty"
	BLECommand   string `json:"ble_command"`   // what the monitor writes to the face
	CreatedAt    int64  `json:"created_at"`    // Unix seconds
}

// DisplayTopic is where the command for a monitor is published.
func DisplayTopic(prefix, deviceID string) string { return prefix + "/display/" + deviceID }

// AckTopic is where a monitor acknowledges.
func AckTopic(prefix, deviceID string) string { return prefix + "/display/ack/" + deviceID }

func newCommand(deviceID string, d db.GetCurrentDisplayRow) Command {
	return Command{
		SchemaVersion: SchemaDisplay, Type: "display", DeviceID: deviceID,
		BindingEpoch: d.Epoch.String(), Revision: d.Revision, SubDeviceID: d.FaceID,
		Emoji: d.Emoji, BLECommand: mood.FaceFile(d.Emoji), CreatedAt: d.UpdatedAt.Unix(),
	}
}

// Ack statuses.
const (
	AckWritten = "gatt_written" // the monitor wrote the command to the face over Bluetooth
	AckFailed  = "failed"
)

// Ack is a monitor's answer to a Command.
type Ack struct {
	DeviceID     string
	BindingEpoch string
	Revision     int64
	SubDeviceID  string
	Status       string
	At           time.Time
	ErrorCode    string // set when Status is failed
}

// InvalidError means an acknowledgement breaks the protocol and never will be accepted.
type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return "invalid display acknowledgement: " + e.Reason }

func invalid(format string, args ...any) error {
	return &InvalidError{Reason: fmt.Sprintf(format, args...)}
}

var (
	ackFields = map[string]bool{
		"schema_version": true, "type": true, "id": true, "binding_epoch": true, "revision": true,
		"sub_device_id": true, "status": true, "ts": true, "error_code": true,
		// added by the IoT rule
		"topic_device_id": true, "mqtt_topic": true, "mqtt_client_id": true,
	}
	ackErrorCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// ParseAck checks the body of a message from the acknowledgement queue: what the monitor
// published on <prefix>/display/ack/<device id>, plus the fields the IoT rule adds. It is
// as strict as plantie's worker: a field that is not part of the contract is an error.
func ParseAck(body []byte, topicPrefix string) (*Ack, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return nil, invalid("the body is not a JSON object")
	}
	if dec.More() {
		return nil, invalid("the body holds more than one JSON value")
	}
	for field := range raw {
		if !ackFields[field] {
			return nil, invalid("field %q is not part of the acknowledgement", field)
		}
	}
	if raw["schema_version"] != SchemaDisplayAck {
		return nil, invalid("schema_version must be %s", SchemaDisplayAck)
	}
	if raw["type"] != "display_ack" {
		return nil, invalid("type must be display_ack")
	}
	text := func(field string) (string, error) {
		s, _ := raw[field].(string)
		if s = strings.TrimSpace(s); s == "" {
			return "", invalid("%s is missing", field)
		}
		return s, nil
	}
	id, err := text("id")
	if err != nil {
		return nil, err
	}
	topicID, err := text("topic_device_id")
	if err != nil {
		return nil, err
	}
	topic, err := text("mqtt_topic")
	if err != nil {
		return nil, err
	}
	// The same identity check as for readings: only the monitor's own certificate may
	// publish on its topic.
	if topic != AckTopic(topicPrefix, id) || topicID != id {
		return nil, invalid("the device id differs between topic and payload, or the topic is not %s", AckTopic(topicPrefix, "<device id>"))
	}
	if client, present := raw["mqtt_client_id"]; present && client != nil && client != id {
		return nil, invalid("mqtt_client_id differs from the device id")
	}

	ack := &Ack{DeviceID: id}
	if ack.BindingEpoch, err = text("binding_epoch"); err != nil {
		return nil, err
	}
	whole := func(field string, min int64) (int64, error) {
		n, ok := raw[field].(json.Number)
		if !ok {
			return 0, invalid("%s must be a whole number", field)
		}
		v, err := n.Int64()
		if err != nil || v < min {
			return 0, invalid("%s must be a whole number of at least %d", field, min)
		}
		return v, nil
	}
	if ack.Revision, err = whole("revision", 1); err != nil {
		return nil, err
	}
	if ack.SubDeviceID, err = text("sub_device_id"); err != nil {
		return nil, err
	}
	if len(ack.SubDeviceID) > 100 {
		return nil, invalid("sub_device_id is longer than 100 characters")
	}
	ts, err := whole("ts", 0)
	if err != nil {
		return nil, err
	}
	ack.At = time.Unix(ts, 0).UTC()

	ack.Status, _ = raw["status"].(string)
	code, present := raw["error_code"]
	if !present {
		return nil, invalid("error_code is missing (null when there was no error)")
	}
	switch ack.Status {
	case AckWritten:
		if code != nil {
			return nil, invalid("error_code must be null when status is %s", AckWritten)
		}
	case AckFailed:
		s, _ := code.(string)
		if !ackErrorCode.MatchString(s) {
			return nil, invalid("error_code must be an upper-case code when status is failed")
		}
		ack.ErrorCode = s
	default:
		return nil, invalid("status must be %s or %s", AckWritten, AckFailed)
	}
	return ack, nil
}

// normalise turns a value into what decoding its JSON gives, so that a document built here
// and one read back from the cloud can be compared.
func normalise(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// withoutNulls drops the keys whose value is null. A shadow does that too: writing null
// removes a key, so a document read back never has them.
func withoutNulls(doc map[string]any) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		if v != nil {
			out[k] = v
		}
	}
	return out
}
