package display

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const prefix = "plantie-test"

// validAck is what a monitor publishes after writing a command to its face, with the
// fields the IoT rule adds.
func validAck() map[string]any {
	return map[string]any{
		"schema_version": "t5.display-ack.v1", "type": "display_ack", "id": "Plantiemoji-000042",
		"binding_epoch": "0193a1f2-7c1e-7a0b-9d2e-5a1b2c3d4e5f", "revision": 7, "sub_device_id": "PE-1B5F244A",
		"status": "gatt_written", "ts": 1795168800, "error_code": nil,
		"topic_device_id": "Plantiemoji-000042", "mqtt_client_id": "Plantiemoji-000042",
		"mqtt_topic": "plantie-test/display/ack/Plantiemoji-000042",
	}
}

func body(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()
	ack := validAck()
	if change != nil {
		change(ack)
	}
	raw, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParseAck(t *testing.T) {
	ack, err := ParseAck(body(t, nil), prefix)
	if err != nil {
		t.Fatal(err)
	}
	if ack.DeviceID != "Plantiemoji-000042" || ack.Revision != 7 || ack.SubDeviceID != "PE-1B5F244A" || ack.Status != AckWritten ||
		ack.BindingEpoch != "0193a1f2-7c1e-7a0b-9d2e-5a1b2c3d4e5f" || ack.At.Unix() != 1795168800 || ack.ErrorCode != "" {
		t.Errorf("ack = %+v", ack)
	}
	failed, err := ParseAck(body(t, func(a map[string]any) { a["status"], a["error_code"] = "failed", "BLE_TIMEOUT" }), prefix)
	if err != nil || failed.Status != AckFailed || failed.ErrorCode != "BLE_TIMEOUT" {
		t.Errorf("failed ack = %+v, %v", failed, err)
	}
	// The rule's client id is optional, as with plantie.
	if _, err := ParseAck(body(t, func(a map[string]any) { delete(a, "mqtt_client_id") }), prefix); err != nil {
		t.Errorf("without mqtt_client_id: %v", err)
	}
}

func TestParseAckRefusesWhatIsNotAnAcknowledgement(t *testing.T) {
	cases := map[string]struct {
		change func(map[string]any)
		want   string
	}{
		"a field outside the contract": {func(a map[string]any) { a["emoji"] = "happy" }, `"emoji"`},
		"another schema":               {func(a map[string]any) { a["schema_version"] = "t5.display.v1" }, "schema_version"},
		"another type":                 {func(a map[string]any) { a["type"] = "display" }, "type"},
		"no device id":                 {func(a map[string]any) { delete(a, "id") }, "id is missing"},
		"another device's topic":       {func(a map[string]any) { a["mqtt_topic"] = "plantie-test/display/ack/Plantiemoji-000043" }, "device id differs"},
		"the readings topic":           {func(a map[string]any) { a["mqtt_topic"] = "plantie-test/data/Plantiemoji-000042" }, "topic"},
		"another environment's topic":  {func(a map[string]any) { a["mqtt_topic"] = "plantie-prod/display/ack/Plantiemoji-000042" }, "topic"},
		"rule and payload disagree":    {func(a map[string]any) { a["topic_device_id"] = "Plantiemoji-000043" }, "device id differs"},
		"client id of another device":  {func(a map[string]any) { a["mqtt_client_id"] = "Plantiemoji-000043" }, "mqtt_client_id"},
		"no epoch":                     {func(a map[string]any) { a["binding_epoch"] = " " }, "binding_epoch"},
		"revision zero":                {func(a map[string]any) { a["revision"] = 0 }, "revision"},
		"revision as text":             {func(a map[string]any) { a["revision"] = "7" }, "revision"},
		"revision with a fraction":     {func(a map[string]any) { a["revision"] = 7.5 }, "revision"},
		"no face":                      {func(a map[string]any) { delete(a, "sub_device_id") }, "sub_device_id"},
		"a face id that is too long":   {func(a map[string]any) { a["sub_device_id"] = strings.Repeat("x", 101) }, "sub_device_id"},
		"an unknown status":            {func(a map[string]any) { a["status"] = "shown" }, "status"},
		"a negative time":              {func(a map[string]any) { a["ts"] = -1 }, "ts"},
		"no error_code field":          {func(a map[string]any) { delete(a, "error_code") }, "error_code is missing"},
		"an error code with success":   {func(a map[string]any) { a["error_code"] = "BLE_TIMEOUT" }, "must be null"},
		"failure without a code":       {func(a map[string]any) { a["status"] = "failed" }, "upper-case code"},
		"failure with free text":       {func(a map[string]any) { a["status"], a["error_code"] = "failed", "could not connect" }, "upper-case code"},
	}
	for name, c := range cases {
		_, err := ParseAck(body(t, c.change), prefix)
		var bad *InvalidError
		if !errors.As(err, &bad) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want a refusal mentioning %q", name, err, c.want)
		}
	}
	for name, raw := range map[string]string{"not JSON": "status=ok", "a list": "[]", "null": "null", "two values": "{} {}"} {
		if _, err := ParseAck([]byte(raw), prefix); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// What a monitor on battery writes back, and what it is taken to mean.
func TestShadowConfirmation(t *testing.T) {
	ready := map[string]any{
		"schema_version": SchemaDisplayShadow, "device_id": "Plantiemoji-000042", "status": "ready", "revision": 4.0,
		"binding_id": "b-1", "binding_epoch": "e-1", "sub_device_id": "PE-1B5F244A", "emoji": "thirsty",
		"ble_command": "emoji-thirsty.gif", "source_ts": 1795168800.0, "evaluated_ts": 1795168800.0, "evaluation_id": "v-1",
		"result_kind": "calculated",
	}
	inactive := map[string]any{
		"schema_version": SchemaDisplayShadow, "device_id": "Plantiemoji-000042", "status": "inactive", "revision": 5.0,
		"binding_id": "b-1", "binding_epoch": nil, "sub_device_id": nil, "emoji": nil, "ble_command": nil, "source_ts": nil,
		"evaluated_ts": nil, "evaluation_id": nil, "result_kind": nil,
	}
	result := func(doc map[string]any, status string, more map[string]any) map[string]any {
		r := map[string]any{"status": status, "error_code": ""}
		for _, key := range shadowIdentity {
			if doc[key] != nil {
				r[key] = doc[key]
			}
		}
		for k, v := range more {
			r[k] = v
		}
		return r
	}
	cases := []struct {
		name     string
		payload  map[string]any
		reported map[string]any
		want     string
		code     string
	}{
		{"written", ready, map[string]any{"display": withoutNulls(ready), "apply_result": result(ready, "written", nil)}, ShadowWritten, ""},
		{"no answer yet", ready, map[string]any{"bootstrap": true}, "", ""},
		{"an answer to the revision before", ready,
			map[string]any{"display": withoutNulls(ready), "apply_result": result(ready, "written", map[string]any{"revision": 3.0})}, "", ""},
		{"an answer for another face", ready,
			map[string]any{"display": withoutNulls(ready), "apply_result": result(ready, "written", map[string]any{"sub_device_id": "PE-OTHER"})}, "", ""},
		{"written, but the echo shows another emoji", ready,
			map[string]any{"display": map[string]any{"emoji": "happy"}, "apply_result": result(ready, "written", nil)}, "", ""},
		{"failed needs no echo", ready, map[string]any{"apply_result": result(ready, "failed", map[string]any{"error_code": "ble_timeout"})}, ShadowFailed, "ble_timeout"},
		{"failed with free text", ready, map[string]any{"apply_result": result(ready, "failed", map[string]any{"error_code": "Could not connect!"})}, ShadowFailed, "invalid_error_code"},
		{"inactive for a document that has something to show", ready,
			map[string]any{"display": withoutNulls(ready), "apply_result": result(ready, "inactive", nil)}, "", ""},
		{"inactive confirmed", inactive, map[string]any{"display": withoutNulls(inactive), "apply_result": result(inactive, "inactive", nil)}, ShadowInactive, ""},
		{"written for a document with nothing to show", inactive,
			map[string]any{"display": withoutNulls(inactive), "apply_result": result(inactive, "written", nil)}, "", ""},
		{"an unknown status", ready, map[string]any{"display": withoutNulls(ready), "apply_result": result(ready, "done", nil)}, "", ""},
	}
	for _, c := range cases {
		status, said := confirmation(c.reported, c.payload, withoutNulls(c.payload))
		if status != c.want {
			t.Errorf("%s: status %q, want %q", c.name, status, c.want)
			continue
		}
		if status != "" && (said["error_code"] != c.code || said["revision"] != c.payload["revision"]) {
			t.Errorf("%s: recorded %v", c.name, said)
		}
	}
}
