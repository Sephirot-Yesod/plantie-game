// Package iotingest takes in what the monitor itself sends.
//
// The hardware is the one the older plantie system uses (its T5 / RootSnorkel sensor). It
// publishes JSON over MQTT to AWS IoT Core on "<prefix>/data/<device id>"; an IoT rule
// copies every message to an SQS queue and adds where it came from (topic_device_id,
// mqtt_topic, mqtt_client_id). This package checks such a message the way plantie does
// (plantie: server/app/services/aws_iot_telemetry_worker.py, and its
// doc/PROTOCOL.plantiemoji-device.md) and stores the readings through the same ingest
// service as the HTTP upload paths. See doc/PROTOCOL.device.md.
package iotingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Kind is the message type the device declares.
type Kind string

// Message types of the plantie device protocol.
const (
	KindTelemetry Kind = "telemetry"       // one sample, taken at ts
	KindBatch     Kind = "telemetry_batch" // 1..24 samples, each with its own time
	KindStateSync Kind = "state_sync"      // no samples: start-up, mode change, watch expired
	KindEvent     Kind = "event"           // free-form device event; accepted and not used
)

// Communication modes: the device samples every five minutes and sends either every five
// minutes or once an hour, and decides between the two by itself.
const (
	ModeNormal = "NORMAL_5M"
	ModeEco    = "ECO_60M"
)

// How the monitor is powered, which decides how its face is reached (see package display).
const (
	PowerActive  = "active"
	PowerBattery = "battery"
)

// Message is a checked device message.
type Message struct {
	DeviceID string
	Kind     Kind
	SentAt   time.Time
	// Battery is the monitor's own battery in percent; nil when not sent or sent as -1 (unknown).
	Battery           *int32
	SoftwareVersion   string
	HardwareVersion   string
	CommunicationMode string // "" for the single-sample format
	// PowerMode is "active" (plugged in: the monitor is connected and takes commands) or
	// "battery" (it sleeps between reports). A message that does not say counts as battery,
	// as with plantie: that is what the firmware before the field existed did.
	PowerMode string
	// FaceID names the screen attached to the monitor (sub_device.id); "" when there is none.
	FaceID  string
	Records []Record
}

// Record is one sample. A nil value was not measured: missing, -1 ("unknown" in this
// protocol), flagged by the device as not ok, or outside what the sensor can physically read.
type Record struct {
	At           time.Time
	Temperature  *float64 // °C
	Humidity     *float64 // % relative humidity
	Light        *float64 // lux
	SoilMoisture *float64 // %, the device's params.soil.humidity
}

// Empty reports whether a record carries none of the three values this product stores a
// reading for.
func (r Record) Empty() bool {
	return r.Temperature == nil && r.Humidity == nil && r.SoilMoisture == nil
}

// ReportIntervalMin is how often the device is sending, in minutes, when it said so.
func (m *Message) ReportIntervalMin() *int32 {
	var minutes int32
	switch m.CommunicationMode {
	case ModeNormal:
		minutes = 5
	case ModeEco:
		minutes = 60
	default:
		return nil
	}
	return &minutes
}

// Limits is what Parse checks against besides the shape of the message.
type Limits struct {
	Now             time.Time
	TopicPrefix     string        // the configured first topic level, e.g. plantie-prod
	FutureTolerance time.Duration // how far ahead of Now a device clock may be
	MaxAge          time.Duration // of the message itself (ts)
	BackfillMaxAge  time.Duration // of a sample inside a batch (sampled_at)
	MaxRecords      int
}

// InvalidError says why a message was refused. Such a message will never become valid, so
// the queue worker leaves it to the queue's dead-letter policy, as plantie does.
type InvalidError struct{ Reason string }

func (e *InvalidError) Error() string { return "invalid device message: " + e.Reason }

func invalid(format string, args ...any) error {
	return &InvalidError{Reason: fmt.Sprintf(format, args...)}
}

// IsInvalid reports whether err says the message itself is wrong.
func IsInvalid(err error) bool {
	var e *InvalidError
	return errors.As(err, &e)
}

// deviceID is what this backend accepts as a device id (the devices.serial column). The
// ids plantie's provisioning hands out (Plantiemoji-000042) fit.
var deviceID = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)

// What the sensors can physically read; anything else is not a measurement.
const (
	minTemperature, maxTemperature = -40.0, 85.0
	maxLight                       = 300000.0
)

var qualityValues = map[string]bool{"ok": true, "read_failed": true, "out_of_range": true, "not_installed": true}

// Parse checks the body of a queue message: the device's JSON plus the three fields the
// IoT rule adds. It accepts everything plantie's worker accepts; unknown fields are ignored.
func Parse(body []byte, lim Limits) (*Message, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // "ts" must be a whole number, which float64 could not tell apart
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return nil, invalid("the body is not a JSON object")
	}
	if dec.More() {
		return nil, invalid("the body holds more than one JSON value")
	}

	topicID, err := requiredString(raw, "topic_device_id")
	if err != nil {
		return nil, err
	}
	topic, err := requiredString(raw, "mqtt_topic")
	if err != nil {
		return nil, err
	}
	payloadID, err := requiredString(raw, "id")
	if err != nil {
		return nil, err
	}
	clientID, err := requiredString(raw, "mqtt_client_id")
	if err != nil {
		return nil, err
	}
	// The same id four times: in the topic (which AWS IoT only lets the device's own
	// certificate publish on), as extracted from it by the rule, as the MQTT client id, and
	// inside the payload. Any difference means the message is not from who it says.
	parts := strings.Split(topic, "/")
	if len(parts) != 3 || parts[0] != lim.TopicPrefix || parts[1] != "data" {
		return nil, invalid("mqtt_topic must be %s/data/<device id>", lim.TopicPrefix)
	}
	if parts[2] != topicID || payloadID != topicID || clientID != topicID {
		return nil, invalid("the device id differs between topic, client id and payload")
	}
	if !deviceID.MatchString(topicID) {
		return nil, invalid("device id %q is not 4 to 64 letters, digits, '-' or '_'", topicID)
	}

	sentAt, err := unixSeconds(raw, "ts")
	if err != nil {
		return nil, err
	}
	if sentAt.After(lim.Now.Add(lim.FutureTolerance)) {
		return nil, invalid("ts is in the future")
	}
	if lim.MaxAge > 0 && lim.Now.Sub(sentAt) > lim.MaxAge {
		return nil, invalid("ts is older than %s", lim.MaxAge)
	}

	msg := &Message{DeviceID: topicID, SentAt: sentAt}
	kind, _ := raw["type"].(string)
	switch Kind(kind) {
	case KindEvent:
		msg.Kind = KindEvent
		return msg, nil // nothing in an event is used; its identity is all that was checked
	case KindTelemetry, KindBatch, KindStateSync:
		msg.Kind = Kind(kind)
	default:
		return nil, invalid("type must be telemetry, telemetry_batch, state_sync or event")
	}
	if err := parseHeader(raw, msg); err != nil {
		return nil, err
	}

	switch msg.Kind {
	case KindTelemetry:
		// Fields that only the batch format may carry (plantie refuses them here too).
		for _, reserved := range []string{"boot_id", "sample_seq", "communication_mode", "quality", "packet", "versions"} {
			if _, present := raw[reserved]; present {
				return nil, invalid("a single telemetry message must not carry %s", reserved)
			}
		}
		rec, err := parseRecord(raw, "", sentAt)
		if err != nil {
			return nil, err
		}
		msg.Records = []Record{rec}

	case KindBatch, KindStateSync:
		if err := printable(raw, "boot_id", 64, true); err != nil {
			return nil, err
		}
		mode, _ := raw["communication_mode"].(string)
		if mode != ModeNormal && mode != ModeEco {
			return nil, invalid("communication_mode must be %s or %s", ModeNormal, ModeEco)
		}
		msg.CommunicationMode = mode
		if msg.Kind == KindStateSync {
			if reason, _ := raw["reason"].(string); reason != "watch_expired" && reason != "mode_change" && reason != "startup" {
				return nil, invalid("reason must be watch_expired, mode_change or startup")
			}
			return msg, nil
		}
		if err := printable(raw, "packet_id", 100, true); err != nil {
			return nil, err
		}
		if seq, ok := integer(raw["packet_seq"]); !ok || seq < 0 {
			return nil, invalid("packet_seq must be a whole number, zero or more")
		}
		records, _ := raw["records"].([]any)
		if len(records) == 0 {
			return nil, invalid("records must hold at least one sample")
		}
		if len(records) > lim.MaxRecords {
			return nil, invalid("records holds more than %d samples; send a backlog in several packets", lim.MaxRecords)
		}
		previousSeq, previousAt := int64(-1), time.Time{}
		for i, item := range records {
			where := fmt.Sprintf("records[%d].", i)
			record, ok := item.(map[string]any)
			if !ok {
				return nil, invalid("%s must be an object", strings.TrimSuffix(where, "."))
			}
			seq, ok := integer(record["sample_seq"])
			if !ok || seq < 0 || seq <= previousSeq {
				return nil, invalid("%ssample_seq must be a whole number that increases", where)
			}
			at, err := unixSeconds(record, "sampled_at")
			if err != nil {
				return nil, invalid("%s%s", where, strings.TrimPrefix(err.Error(), "invalid device message: "))
			}
			if at.After(sentAt) {
				return nil, invalid("%ssampled_at is later than the packet's ts", where)
			}
			if i > 0 && !at.After(previousAt) {
				return nil, invalid("%ssampled_at must increase from one sample to the next", where)
			}
			if lim.BackfillMaxAge > 0 && lim.Now.Sub(at) > lim.BackfillMaxAge {
				return nil, invalid("%ssampled_at is older than %s", where, lim.BackfillMaxAge)
			}
			if elapsed, present := record["elapsed_ms"]; present && elapsed != nil {
				if v, ok := integer(elapsed); !ok || v < 0 {
					return nil, invalid("%selapsed_ms must be a whole number, zero or more", where)
				}
			}
			rec, err := parseRecord(record, where, at)
			if err != nil {
				return nil, err
			}
			msg.Records = append(msg.Records, rec)
			previousSeq, previousAt = seq, at
		}
	}
	return msg, nil
}

// parseHeader reads what a message says about the device itself.
func parseHeader(raw map[string]any, msg *Message) error {
	msg.PowerMode = PowerBattery
	if mode, present := raw["power_mode"]; present {
		s, _ := mode.(string)
		if s != PowerActive && s != PowerBattery {
			return invalid("power_mode must be active or battery")
		}
		msg.PowerMode = s
	}
	if v, present := raw["battery"]; present {
		level, ok := integer(v)
		if !ok || level < -1 || level > 100 {
			return invalid("battery must be a whole number from -1 to 100")
		}
		if level >= 0 {
			b := int32(level)
			msg.Battery = &b
		}
	}
	for field, into := range map[string]*string{"software_version": &msg.SoftwareVersion, "hardware_version": &msg.HardwareVersion} {
		v, present := raw[field]
		if !present || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return invalid("%s must be a non-empty string", field)
		}
		// Kept only if it can be stored and shown as it is.
		if s = strings.TrimSpace(s); len(s) <= 40 && isPrintableASCII(s, true) {
			*into = s
		}
	}
	if sub, present := raw["sub_device"]; present {
		face, ok := sub.(map[string]any)
		if !ok {
			return invalid("sub_device must be an object")
		}
		id, err := parseFace(face)
		if err != nil {
			return err
		}
		msg.FaceID = id
	}
	return nil
}

var faceMAC = regexp.MustCompile(`^[0-9A-F]{2}(:[0-9A-F]{2}){5}$`)

// parseFace checks what a message says about the attached screen and returns its id, ""
// when the monitor reports none.
func parseFace(face map[string]any) (string, error) {
	id := ""
	if v, present := face["id"]; present {
		s, ok := v.(string)
		if !ok {
			return "", invalid("sub_device.id must be a string")
		}
		// No spaces: the id travels in topics, shadow documents and Bluetooth commands.
		if s != "" && (len(s) > 100 || !isPrintableASCII(s, false)) {
			return "", invalid("sub_device.id must be 1 to 100 printable ASCII characters")
		}
		id = s
	}
	if v, present := face["mac"]; present {
		s, ok := v.(string)
		if !ok {
			return "", invalid("sub_device.mac must be a string")
		}
		if strings.TrimSpace(s) != "" && !faceMAC.MatchString(s) {
			return "", invalid("sub_device.mac must look like AA:BB:CC:DD:EE:FF")
		}
	}
	if v, present := face["battery"]; present {
		if level, ok := integer(v); !ok || level < -1 || level > 100 {
			return "", invalid("sub_device.battery must be a whole number from -1 to 100")
		}
	}
	// Absent or null: the version is not known. A face that is there must not send "".
	if v, present := face["software_version"]; present && v != nil {
		if s, ok := v.(string); !ok || (id != "" && strings.TrimSpace(s) == "") {
			return "", invalid("sub_device.software_version must be a non-empty string")
		}
	}
	return id, nil
}

// parseRecord reads params and quality of one sample (a batch record, or the body of a
// single telemetry message).
func parseRecord(raw map[string]any, where string, at time.Time) (Record, error) {
	rec := Record{At: at}
	quality := map[string]string{}
	if q, present := raw["quality"]; present && q != nil {
		flags, ok := q.(map[string]any)
		if !ok {
			return rec, invalid("%squality must be an object", where)
		}
		for _, channel := range []string{"temperature", "humidity", "light", "soil"} {
			v, present := flags[channel]
			if !present {
				continue
			}
			s, _ := v.(string)
			if !qualityValues[s] {
				return rec, invalid("%squality.%s must be ok, read_failed, out_of_range or not_installed", where, channel)
			}
			quality[channel] = s
		}
	}
	p, present := raw["params"]
	if !present || p == nil {
		return rec, nil
	}
	params, ok := p.(map[string]any)
	if !ok {
		return rec, invalid("%sparams must be an object", where)
	}
	read := func(from map[string]any, field, label, channel string, lo, hi float64) (*float64, error) {
		v, present := from[field]
		if !present {
			return nil, nil
		}
		n, ok := v.(json.Number)
		if !ok {
			return nil, invalid("%sparams.%s must be a number", where, label)
		}
		f, err := n.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, invalid("%sparams.%s must be a number", where, label)
		}
		if f == -999 {
			// The placeholder of older firmware. plantie refuses the message, so that such
			// firmware is noticed instead of quietly producing gaps.
			return nil, invalid("%sparams.%s is -999; an unknown value is sent as -1", where, label)
		}
		if f == -1 || (channel != "" && quality[channel] != "" && quality[channel] != "ok") || f < lo || f > hi {
			return nil, nil // not a measurement
		}
		return &f, nil
	}
	var err error
	if rec.Temperature, err = read(params, "temperature", "temperature", "temperature", minTemperature, maxTemperature); err != nil {
		return rec, err
	}
	if rec.Humidity, err = read(params, "humidity", "humidity", "humidity", 0, 100); err != nil {
		return rec, err
	}
	if rec.Light, err = read(params, "light", "light", "light", 0, maxLight); err != nil {
		return rec, err
	}
	if _, err = read(params, "pressure", "pressure", "", math.Inf(-1), math.Inf(1)); err != nil {
		return rec, err
	}
	if s, present := params["soil"]; present && s != nil {
		soil, ok := s.(map[string]any)
		if !ok {
			return rec, invalid("%sparams.soil must be an object", where)
		}
		// soil.humidity is the soil moisture in percent, stored as the device sends it.
		if rec.SoilMoisture, err = read(soil, "humidity", "soil.humidity", "soil", 0, 100); err != nil {
			return rec, err
		}
		for _, field := range []string{"temperature", "ec", "ph", "n", "p", "k"} {
			if _, err = read(soil, field, "soil."+field, "", math.Inf(-1), math.Inf(1)); err != nil {
				return rec, err
			}
		}
	}
	return rec, nil
}

func requiredString(raw map[string]any, field string) (string, error) {
	s, _ := raw[field].(string)
	if s = strings.TrimSpace(s); s == "" {
		return "", invalid("%s is missing", field)
	}
	return s, nil
}

// unixSeconds reads a whole number of seconds since 1970.
func unixSeconds(raw map[string]any, field string) (time.Time, error) {
	v, ok := integer(raw[field])
	if !ok || v < 0 || v > 1<<40 {
		return time.Time{}, invalid("%s must be a time in whole Unix seconds", field)
	}
	return time.Unix(v, 0).UTC(), nil
}

// integer accepts a JSON number without a fraction ("95", and "95.0" as the IoT rule may
// rewrite it), never a boolean or a string.
func integer(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	if i, err := n.Int64(); err == nil {
		return i, true
	}
	f, err := n.Float64()
	if err != nil || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		return 0, false
	}
	return int64(f), true
}

func printable(raw map[string]any, field string, max int, required bool) error {
	v, present := raw[field]
	if !present || v == nil {
		if required {
			return invalid("%s is missing", field)
		}
		return nil
	}
	s, ok := v.(string)
	if !ok || s == "" || len(s) > max || !isPrintableASCII(s, false) {
		return invalid("%s must be 1 to %d printable ASCII characters", field, max)
	}
	return nil
}

func isPrintableASCII(s string, spaces bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c > 0x7E || c < 0x20 || (c == 0x20 && !spaces) {
			return false
		}
	}
	return true
}
