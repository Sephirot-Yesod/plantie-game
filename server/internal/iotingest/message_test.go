package iotingest

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 2024-05-15T09:00:00Z, one hour after the packet below was sent.
var now = time.Unix(1715763600+3600, 0).UTC()

func limits() Limits {
	return Limits{Now: now, TopicPrefix: "plantie-dev", FutureTolerance: 5 * time.Minute, MaxAge: 72 * time.Hour, BackfillMaxAge: 7 * 24 * time.Hour, MaxRecords: 24}
}

// The single-sample message of plantie's test fixtures (server/tests/fixtures/aws_iot/telemetry_valid.json).
const single = `{"id":"sensor-001","type":"telemetry","ts":1715760000,"battery":95,"power_mode":"active",
 "sub_device":{"id":"sub-001","mac":"AA:BB:CC:DD:EE:FF","battery":88},
 "params":{"temperature":23.5,"humidity":60.2,"light":120.0,"pressure":1013.2,
  "soil":{"temperature":20.1,"humidity":35.5,"ec":0.8,"ph":6.5,"n":120,"p":45,"k":200}},
 "topic_device_id":"sensor-001","mqtt_topic":"plantie-dev/data/sensor-001","mqtt_client_id":"sensor-001"}`

// A low-power batch as in plantie's doc/PROTOCOL.plantiemoji-device.md, section 3.3.
const batch = `{"id":"Plantiemoji-000042","type":"telemetry_batch","ts":1715763600,"boot_id":"b7f3a1","packet_id":"b7f3a1-000041",
 "packet_seq":41,"communication_mode":"ECO_60M","power_mode":"active","battery":95,
 "hardware_version":"T5-1.2","software_version":"2.3.0",
 "sub_device":{"id":"PE-1B5F244A","mac":"AA:BB:CC:DD:EE:FF","battery":88,"software_version":"1.0.0.3"},
 "plant_profile_version":"monstera_deliciosa@3","rule_version":"combined_monstera_v1.3","policy_version":"3f9c",
 "mode_change":{"from":"NORMAL_5M","to":"ECO_60M","reasons":["eco_return_confirmed"],"at":1715760000},
 "risk_snapshot":{"ts":1715763600,"screen_state":"NORMAL","active_level":0,"dominant_reason":null,"levels":{"TEMP_HIGH":0},"watch_until":{}},
 "lost_ranges":[],
 "records":[
  {"sample_seq":480,"sampled_at":1715763000,"elapsed_ms":86400300,
   "params":{"temperature":25.1,"humidity":65.0,"light":1100.5,"pressure":1013.2,"soil":{"temperature":22.0,"humidity":45.5,"ec":1.2,"ph":6.8,"n":50,"p":30,"k":40}},
   "quality":{"temperature":"ok","humidity":"ok","light":"ok","soil":"ok"}},
  {"sample_seq":481,"sampled_at":1715763300,"elapsed_ms":86700300,
   "params":{"temperature":25.3,"humidity":-1,"light":1200.5,"soil":{"humidity":45.0}},
   "quality":{"temperature":"ok","humidity":"read_failed","light":"ok","soil":"ok"}},
  {"sample_seq":482,"sampled_at":1715763600,
   "params":{"temperature":25.4,"humidity":64.8,"soil":{"humidity":44.9}},
   "quality":{"temperature":"ok","humidity":"ok","soil":"out_of_range"}}],
 "topic_device_id":"Plantiemoji-000042","mqtt_topic":"plantie-dev/data/Plantiemoji-000042","mqtt_client_id":"Plantiemoji-000042"}`

const stateSync = `{"id":"Plantiemoji-000042","type":"state_sync","ts":1715763600,"boot_id":"b7f3a1","communication_mode":"NORMAL_5M",
 "power_mode":"active","reason":"startup","mode_change":null,
 "topic_device_id":"Plantiemoji-000042","mqtt_topic":"plantie-dev/data/Plantiemoji-000042","mqtt_client_id":"Plantiemoji-000042"}`

func val(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestParseTheMessagesPlantiesDevicesSend(t *testing.T) {
	msg, err := Parse([]byte(single), limits())
	if err != nil {
		t.Fatal(err)
	}
	if msg.DeviceID != "sensor-001" || msg.Kind != KindTelemetry || !msg.SentAt.Equal(time.Unix(1715760000, 0)) || msg.CommunicationMode != "" ||
		msg.Battery == nil || *msg.Battery != 95 || msg.ReportIntervalMin() != nil || len(msg.Records) != 1 {
		t.Fatalf("single = %+v", msg)
	}
	if r := msg.Records[0]; !r.At.Equal(msg.SentAt) || val(r.Temperature) != 23.5 || val(r.Humidity) != 60.2 || val(r.Light) != 120.0 || val(r.SoilMoisture) != 35.5 {
		t.Errorf("single record = %v %v %v %v at %s", val(r.Temperature), val(r.Humidity), val(r.Light), val(r.SoilMoisture), r.At)
	}

	msg, err = Parse([]byte(batch), limits())
	if err != nil {
		t.Fatal(err)
	}
	if msg.DeviceID != "Plantiemoji-000042" || msg.Kind != KindBatch || msg.CommunicationMode != ModeEco || *msg.ReportIntervalMin() != 60 ||
		msg.SoftwareVersion != "2.3.0" || msg.HardwareVersion != "T5-1.2" || len(msg.Records) != 3 {
		t.Fatalf("batch = %+v", msg)
	}
	first, second, third := msg.Records[0], msg.Records[1], msg.Records[2]
	if !first.At.Equal(time.Unix(1715763000, 0)) || val(first.Temperature) != 25.1 || val(first.Humidity) != 65.0 || val(first.SoilMoisture) != 45.5 {
		t.Errorf("first record = %+v", first)
	}
	// -1 is "unknown", and a channel the device flags is not a measurement either.
	if second.Humidity != nil || val(second.Temperature) != 25.3 || val(second.SoilMoisture) != 45.0 {
		t.Errorf("second record: humidity %v", val(second.Humidity))
	}
	if third.SoilMoisture != nil || val(third.Humidity) != 64.8 || third.Empty() {
		t.Errorf("third record: soil %v", val(third.SoilMoisture))
	}

	msg, err = Parse([]byte(stateSync), limits())
	if err != nil || msg.Kind != KindStateSync || len(msg.Records) != 0 || *msg.ReportIntervalMin() != 5 {
		t.Fatalf("state_sync = %+v, %v", msg, err)
	}
}

// change parses a valid message, lets the test alter it, and serialises it again.
func change(t *testing.T, base string, alter func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(base))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	alter(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func records(m map[string]any) []any { return m["records"].([]any) }
func record(m map[string]any, i int) map[string]any {
	return records(m)[i].(map[string]any)
}

func TestParseRefusesWhatPlantieRefuses(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		alter  func(m map[string]any)
		reason string
	}{
		{"a different id inside the payload", batch, func(m map[string]any) { m["id"] = "Plantiemoji-000043" }, "device id differs"},
		{"a different client id", batch, func(m map[string]any) { m["mqtt_client_id"] = "someone-else" }, "device id differs"},
		{"another device's topic", batch, func(m map[string]any) { m["mqtt_topic"] = "plantie-dev/data/Plantiemoji-000001" }, "device id differs"},
		{"another environment's topic", batch, func(m map[string]any) { m["mqtt_topic"] = "plantie-prod/data/Plantiemoji-000042" }, "mqtt_topic"},
		{"a command topic", batch, func(m map[string]any) { m["mqtt_topic"] = "plantie-dev/command/Plantiemoji-000042" }, "mqtt_topic"},
		{"no rule fields", batch, func(m map[string]any) { delete(m, "topic_device_id") }, "topic_device_id is missing"},
		{"an id with a slash", single, func(m map[string]any) {
			m["id"], m["topic_device_id"], m["mqtt_client_id"], m["mqtt_topic"] = "a/b", "a/b", "a/b", "plantie-dev/data/a/b"
		}, "mqtt_topic"},
		{"an id with a dot", single, func(m map[string]any) {
			m["id"], m["topic_device_id"], m["mqtt_client_id"], m["mqtt_topic"] = "dev.1234", "dev.1234", "dev.1234", "plantie-dev/data/dev.1234"
		}, "not 4 to 64"},
		{"no ts", single, func(m map[string]any) { delete(m, "ts") }, "ts must be"},
		{"ts as text", single, func(m map[string]any) { m["ts"] = "1715760000" }, "ts must be"},
		{"ts with a fraction", single, func(m map[string]any) { m["ts"] = json.Number("1715760000.5") }, "ts must be"},
		{"ts in the future", single, func(m map[string]any) { m["ts"] = json.Number("1715768000") }, "future"},
		{"ts older than 72 h", single, func(m map[string]any) { m["ts"] = json.Number("1715400000") }, "older than"},
		{"an unknown type", single, func(m map[string]any) { m["type"] = "status" }, "type must be"},
		{"batch fields in a single message", single, func(m map[string]any) { m["boot_id"] = "b1" }, "must not carry boot_id"},
		{"battery 255", single, func(m map[string]any) { m["battery"] = json.Number("255") }, "battery"},
		{"power mode", single, func(m map[string]any) { m["power_mode"] = "solar" }, "power_mode"},
		{"power mode null", single, func(m map[string]any) { m["power_mode"] = nil }, "power_mode"},
		// The attached face (sub_device): its id ends up in topics, shadows and Bluetooth commands.
		{"a face that is not an object", single, func(m map[string]any) { m["sub_device"] = "sub-001" }, "sub_device must be an object"},
		{"a face id that is not text", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": json.Number("7")} }, "sub_device.id"},
		{"a face id with a space", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": "sub 001"} }, "sub_device.id"},
		{"a face id of 101 characters", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": strings.Repeat("x", 101)} }, "sub_device.id"},
		{"a face id with a line break", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": "sub\n001"} }, "sub_device.id"},
		{"a lower-case MAC", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": "sub-001", "mac": "aa:bb:cc:dd:ee:ff"} }, "sub_device.mac"},
		{"a face battery of 101", single, func(m map[string]any) {
			m["sub_device"] = map[string]any{"id": "sub-001", "battery": json.Number("101")}
		}, "sub_device.battery"},
		{"a face with an empty version", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": "sub-001", "software_version": " "} }, "sub_device.software_version"},
		{"an empty version", batch, func(m map[string]any) { m["software_version"] = " " }, "software_version"},
		{"the old placeholder -999", single, func(m map[string]any) { m["params"].(map[string]any)["temperature"] = json.Number("-999") }, "-999"},
		{"-999 in the soil block", single, func(m map[string]any) {
			m["params"].(map[string]any)["soil"].(map[string]any)["ec"] = json.Number("-999")
		}, "-999"},
		{"a value as text", single, func(m map[string]any) { m["params"].(map[string]any)["humidity"] = "60" }, "params.humidity must be a number"},
		{"params as a list", single, func(m map[string]any) { m["params"] = []any{} }, "params must be an object"},
		{"no boot id", batch, func(m map[string]any) { delete(m, "boot_id") }, "boot_id"},
		{"no packet id", batch, func(m map[string]any) { delete(m, "packet_id") }, "packet_id"},
		{"an unknown communication mode", batch, func(m map[string]any) { m["communication_mode"] = "FAST_1M" }, "communication_mode"},
		{"no records", batch, func(m map[string]any) { m["records"] = []any{} }, "at least one sample"},
		{"too many records", batch, func(m map[string]any) {
			var many []any
			for i := 0; i < 25; i++ {
				many = append(many, map[string]any{"sample_seq": json.Number(itoa(500 + i)), "sampled_at": json.Number(itoa(1715760000 + i*60))})
			}
			m["records"] = many
		}, "more than 24"},
		{"sample numbers out of order", batch, func(m map[string]any) { record(m, 1)["sample_seq"] = json.Number("480") }, "sample_seq"},
		{"sample times out of order", batch, func(m map[string]any) { record(m, 1)["sampled_at"] = json.Number("1715763000") }, "sampled_at must increase"},
		{"a sample after the packet was sent", batch, func(m map[string]any) { record(m, 2)["sampled_at"] = json.Number("1715763601") }, "later than the packet"},
		{"a sample older than seven days", batch, func(m map[string]any) { record(m, 0)["sampled_at"] = json.Number("1715000000") }, "older than"},
		{"an unknown quality flag", batch, func(m map[string]any) { record(m, 0)["quality"].(map[string]any)["soil"] = "meh" }, "quality.soil"},
		{"a state_sync without a reason", stateSync, func(m map[string]any) { delete(m, "reason") }, "reason"},
	}
	for _, c := range cases {
		_, err := Parse(change(t, c.base, c.alter), limits())
		if !IsInvalid(err) || !strings.Contains(err.Error(), c.reason) {
			t.Errorf("%s: got %v, want an invalid-message error mentioning %q", c.name, err, c.reason)
		}
	}
	for _, body := range []string{"", "[]", "null", `"text"`, `{"id":`, single + single, `{"ts": NaN}`} {
		if _, err := Parse([]byte(body), limits()); !IsInvalid(err) {
			t.Errorf("body %.20q: got %v", body, err)
		}
	}
}

func TestParseIsNoStricterThanItNeedsToBe(t *testing.T) {
	ok := []struct {
		name  string
		base  string
		alter func(m map[string]any)
		check func(m *Message) bool
	}{
		{"an event is acknowledged without looking inside", single, func(m map[string]any) {
			m["type"] = "event"
			m["params"] = map[string]any{"event_type": "alert", "message": "温度过高", "severity": "warning"}
		}, func(m *Message) bool { return m.Kind == KindEvent && len(m.Records) == 0 }},
		{"whole numbers where the rule rewrote 120.0 as 120", single, func(m map[string]any) {
			m["params"].(map[string]any)["light"] = json.Number("120")
			m["ts"] = json.Number("1715760000.0")
		}, func(m *Message) bool { return val(m.Records[0].Light) == 120.0 }},
		{"unknown battery", single, func(m map[string]any) { m["battery"] = json.Number("-1") }, func(m *Message) bool { return m.Battery == nil }},
		{"a clock two minutes ahead", single, func(m map[string]any) { m["ts"] = json.Number(itoa(int(now.Unix()) + 120)) },
			func(m *Message) bool { return len(m.Records) == 1 }},
		{"a reading no sensor can give is not a measurement", single, func(m map[string]any) {
			p := m["params"].(map[string]any)
			p["temperature"], p["humidity"] = json.Number("150"), json.Number("101")
		}, func(m *Message) bool {
			return m.Records[0].Temperature == nil && m.Records[0].Humidity == nil && m.Records[0].SoilMoisture != nil
		}},
		{"fields nobody told us about", batch, func(m map[string]any) { m["co2"] = json.Number("400"); record(m, 0)["extra"] = true },
			func(m *Message) bool { return len(m.Records) == 3 }},
		{"a sample without params", batch, func(m map[string]any) { delete(record(m, 2), "params") },
			func(m *Message) bool { return m.Records[2].Empty() }},
		{"gaps in the sample numbers", batch, func(m map[string]any) { record(m, 2)["sample_seq"] = json.Number("999") },
			func(m *Message) bool { return len(m.Records) == 3 }},
		{"a version too long to show is dropped, not refused", batch, func(m map[string]any) { m["software_version"] = strings.Repeat("9", 60) },
			func(m *Message) bool { return m.SoftwareVersion == "" }},
		// The face and the power supply, which decide how the screen is reached.
		{"the face and the power mode are read", batch, func(map[string]any) {},
			func(m *Message) bool { return m.FaceID == "PE-1B5F244A" && m.PowerMode == PowerActive }},
		{"no power_mode means battery, as before the field existed", single, func(m map[string]any) { delete(m, "power_mode") },
			func(m *Message) bool { return m.PowerMode == PowerBattery && m.FaceID == "sub-001" }},
		{"no face attached", single, func(m map[string]any) { delete(m, "sub_device") }, func(m *Message) bool { return m.FaceID == "" }},
		{"an empty face id also means none", single, func(m map[string]any) { m["sub_device"] = map[string]any{"id": "", "software_version": ""} },
			func(m *Message) bool { return m.FaceID == "" }},
		{"a face that does not know its version", single, func(m map[string]any) {
			m["sub_device"] = map[string]any{"id": "sub-001", "mac": "", "battery": json.Number("-1"), "software_version": nil}
		}, func(m *Message) bool { return m.FaceID == "sub-001" }},
		{"a status message names the face too", stateSync, func(m map[string]any) { m["sub_device"] = map[string]any{"id": "sub-001"} },
			func(m *Message) bool {
				return m.Kind == KindStateSync && m.FaceID == "sub-001" && m.PowerMode == PowerActive
			}},
	}
	for _, c := range ok {
		msg, err := Parse(change(t, c.base, c.alter), limits())
		if err != nil || !c.check(msg) {
			t.Errorf("%s: %+v, %v", c.name, msg, err)
		}
	}
}

func itoa(i int) string { return strconv.Itoa(i) }
