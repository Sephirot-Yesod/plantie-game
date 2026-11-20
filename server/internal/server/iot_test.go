package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/iotingest"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

// The monitors are plantie's hardware: they report through AWS IoT and are bound by their
// id. These tests feed the server what the queue worker would read from the queue.

func plantieHardware(t *testing.T) *testkit.App {
	return testkit.NewApp(t, testkit.WithConfig(func(c *config.Config) { c.DeviceBindProof = config.BindProofNone }))
}

// queued wraps what a device publishes the way the IoT rule does before it reaches the queue.
func queued(app *testkit.App, payload map[string]any) []byte {
	id, _ := payload["id"].(string)
	payload["topic_device_id"], payload["mqtt_client_id"] = id, id
	payload["mqtt_topic"] = app.Cfg.IoTTopicPrefix + "/data/" + id
	raw, err := json.Marshal(payload)
	if err != nil {
		app.T.Fatal(err)
	}
	return raw
}

func handle(app *testkit.App, payload map[string]any) iotingest.Outcome {
	app.T.Helper()
	out, err := app.Server.IoT.Handle(context.Background(), queued(app, payload))
	if err != nil {
		app.T.Fatalf("device message: %v", err)
	}
	return out
}

// startup is the message a monitor sends when it has joined Wi-Fi.
func startup(serial string, at time.Time) map[string]any {
	return map[string]any{"id": serial, "type": "state_sync", "ts": at.Unix(), "boot_id": "b7f3a1",
		"communication_mode": "NORMAL_5M", "power_mode": "active", "reason": "startup"}
}

var sampleSeq = 100

// sample is one record of a batch; a negative value means "unknown" and is sent as -1.
func sample(at time.Time, temperature, humidity, soil float64) map[string]any {
	sampleSeq++
	return map[string]any{"sample_seq": sampleSeq, "sampled_at": at.Unix(),
		"params":  map[string]any{"temperature": temperature, "humidity": humidity, "light": 1200.5, "soil": map[string]any{"humidity": soil, "ec": 1.2, "ph": 6.8}},
		"quality": map[string]any{"temperature": "ok", "humidity": "ok", "light": "ok", "soil": "ok"}}
}

func packet(serial string, sentAt time.Time, mode string, samples ...map[string]any) map[string]any {
	records := make([]any, len(samples))
	for i, s := range samples {
		records[i] = s
	}
	return map[string]any{"id": serial, "type": "telemetry_batch", "ts": sentAt.Unix(), "boot_id": "b7f3a1",
		"packet_id": "b7f3a1-" + sentAt.Format("150405"), "packet_seq": sampleSeq, "communication_mode": mode, "power_mode": "active",
		"battery": 95, "hardware_version": "T5-1.2", "software_version": "2.3.0",
		"sub_device": map[string]any{"id": "PE-1B5F244A", "mac": "AA:BB:CC:DD:EE:FF", "battery": 88}, "records": records}
}

func bindByID(c *testkit.Client, serial string) *testkit.Response {
	return c.Do(http.MethodPost, "/devices", map[string]any{"serial": serial})
}

func TestMonitorsAreBoundByIdOnceTheyHaveConnected(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	c := app.Client()
	c.SignIn("")

	// An id the cloud has never heard from cannot be bound: the ids are sequential, and a
	// unit that is still in its box must not be claimable by guessing.
	bindByID(c, serial).Fails(403, "bind_proof_invalid")

	// The monitor is switched on and joins Wi-Fi. Its first message registers it.
	if out := handle(app, startup(serial, app.Clock.Now())); out.Result != iotingest.ResultIgnored || out.DeviceID != serial {
		t.Fatalf("start-up message: %+v", out)
	}
	var res apigen.BindResult
	bindByID(c, serial).OK(200).Into(&res)
	if res.Device.Serial != serial || res.PointsAwarded != 100 || res.AlreadyBound || res.Device.Online {
		t.Fatalf("bind = %+v", res)
	}
	var again apigen.BindResult
	bindByID(c, serial).OK(200).Into(&again)
	if !again.AlreadyBound || again.PointsAwarded != 0 {
		t.Errorf("binding it again = %+v", again)
	}

	// First come, first served: nobody else can take it while it is bound.
	other := app.Client()
	other.SignIn("")
	bindByID(other, serial).Fails(409, "device_bound_elsewhere")

	// A monitor that has been silent for more than two hours cannot be bound until it
	// reports again.
	const second = "Plantiemoji-000043"
	handle(app, startup(second, app.Clock.Now()))
	app.Clock.Advance(2*time.Hour + time.Minute)
	bindByID(other, second).Fails(409, "device_not_seen")
	handle(app, startup(second, app.Clock.Now()))
	bindByID(other, second).OK(200)

	// A claim code sent by an app written for other hardware is simply not needed.
	c.Do(http.MethodDelete, "/devices/"+res.Device.Id.String(), nil).OK(204)
	handle(app, startup(serial, app.Clock.Now()))
	c.Do(http.MethodPost, "/devices", map[string]any{"serial": serial, "claim_code": "whatever"}).OK(200)
}

func TestDeviceMessagesBecomeReadings(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	c := app.Client()
	c.SignIn("")
	handle(app, startup(serial, app.Clock.Now()))
	var bind apigen.BindResult
	bindByID(c, serial).OK(200).Into(&bind)

	// A packet in low-power mode: samples five minutes apart, one with a sensor that failed.
	app.Clock.Advance(20 * time.Minute)
	now := app.Clock.Now()
	eco := packet(serial, now, "ECO_60M",
		sample(now.Add(-10*time.Minute), 24.1, 60.0, 45.5),
		sample(now.Add(-5*time.Minute), 24.3, -1, 45.0),
		sample(now, 24.4, 59.5, 44.8))
	if out := handle(app, eco); out.Result != iotingest.ResultStored || out.Accepted != 3 || out.Rejected != 0 {
		t.Fatalf("batch: %+v", out)
	}
	home := c.Home()
	if home.LatestReading == nil || *home.LatestReading.TemperatureC != 24.4 || *home.LatestReading.SoilMoisturePct != 44.8 ||
		*home.LatestReading.LightLux != 1200.5 || home.Mood.Code != "happy" {
		t.Fatalf("home: reading %+v mood %+v", home.LatestReading, home.Mood)
	}
	d := home.Device
	if !d.Online || *d.BatteryPct != 95 || *d.FirmwareVersion != "2.3.0" || *d.ReportedIntervalMin != 60 || d.Signal != "unknown" || d.Model != "T5-1.2" {
		t.Errorf("device: %+v", d)
	}
	var page apigen.ReadingPage
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/readings", nil).OK(200).Into(&page)
	if len(page.Items) != 3 || page.Items[1].HumidityPct != nil || *page.Items[1].TemperatureC != 24.3 {
		t.Errorf("stored readings: %+v", page.Items)
	}

	// The queue delivers at least once: the same packet again changes nothing.
	if out := handle(app, eco); out.Result != iotingest.ResultNothing || out.Duplicates != 3 || out.Accepted != 0 {
		t.Errorf("the same packet again: %+v", out)
	}

	// The older single-sample format, with an unknown battery level.
	app.Clock.Advance(5 * time.Minute)
	single := map[string]any{"id": serial, "type": "telemetry", "ts": app.Clock.Now().Unix(), "battery": -1, "power_mode": "battery",
		"params": map[string]any{"temperature": 23.5, "humidity": 60.2, "light": 120, "pressure": 1013.2,
			"soil": map[string]any{"temperature": 20.1, "humidity": 35.5, "ec": 0.8, "ph": 6.5, "n": 120, "p": 45, "k": 200}}}
	if out := handle(app, single); out.Result != iotingest.ResultStored || out.Accepted != 1 {
		t.Errorf("single message: %+v", out)
	}
	if home := c.Home(); *home.LatestReading.SoilMoisturePct != 35.5 || *home.Device.BatteryPct != 95 {
		t.Errorf("after the single message: reading %+v battery %v", home.LatestReading, *home.Device.BatteryPct)
	}

	// A sample in which every sensor is flagged is counted and not stored; an event and a
	// status message carry nothing to store.
	app.Clock.Advance(5 * time.Minute)
	blind := sample(app.Clock.Now(), 24, 60, 45)
	blind["quality"] = map[string]any{"temperature": "read_failed", "humidity": "read_failed", "soil": "not_installed"}
	if out := handle(app, packet(serial, app.Clock.Now(), "NORMAL_5M", blind)); out.Result != iotingest.ResultNothing || out.Rejected != 1 {
		t.Errorf("a sample without values: %+v", out)
	}
	event := map[string]any{"id": serial, "type": "event", "ts": app.Clock.Now().Unix(), "params": map[string]any{"event_type": "alert", "severity": "warning"}}
	if out := handle(app, event); out.Result != iotingest.ResultIgnored {
		t.Errorf("event: %+v", out)
	}
	if n := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id); n != 4 {
		t.Errorf("%d readings stored, want 4", n)
	}

	// What is not a valid message is refused with a reason and changes nothing.
	bad := queued(app, packet(serial, app.Clock.Now(), "NORMAL_5M", sample(app.Clock.Now(), 24, 60, 45)))
	var tampered map[string]any
	_ = json.Unmarshal(bad, &tampered)
	tampered["mqtt_client_id"] = "Plantiemoji-000001"
	bad, _ = json.Marshal(tampered)
	if _, err := app.Server.IoT.Handle(context.Background(), bad); !iotingest.IsInvalid(err) {
		t.Errorf("a message whose client id differs: %v", err)
	}
}

func TestReadingsFromJustBeforeBindingAreKept(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	c := app.Client()
	c.SignIn("")

	// The monitor is on and measuring before anyone owns it. A fresh sample is not thrown
	// away: the message stays on the queue.
	measured := app.Clock.Now()
	early := packet(serial, measured, "NORMAL_5M", sample(measured, 22.5, 61, 40))
	if out := handle(app, early); out.Result != iotingest.ResultRetry || out.Done() {
		t.Fatalf("before binding: %+v", out)
	}

	// Three minutes later it is bound, and the queue hands the message out again.
	app.Clock.Advance(3 * time.Minute)
	var bind apigen.BindResult
	bindByID(c, serial).OK(200).Into(&bind)
	if out := handle(app, early); out.Result != iotingest.ResultStored || out.Accepted != 1 {
		t.Fatalf("the same message after binding: %+v", out)
	}
	if home := c.Home(); home.LatestReading == nil || *home.LatestReading.TemperatureC != 22.5 || !home.Device.Online {
		t.Errorf("home right after binding: %+v", home.LatestReading)
	}

	// What it measured half an hour before the binding is not the owner's.
	now := app.Clock.Now()
	old := packet(serial, now, "NORMAL_5M", sample(now.Add(-33*time.Minute), 21, 60, 40))
	if out := handle(app, old); out.Result != iotingest.ResultNothing || out.Rejected != 1 {
		t.Errorf("a sample from half an hour before binding: %+v", out)
	}

	// A monitor nobody owns, with nothing recent to say, is not kept waiting on the queue.
	const stray = "Plantiemoji-000077"
	stale := packet(stray, now, "ECO_60M", sample(now.Add(-40*time.Minute), 20, 50, 30), sample(now.Add(-20*time.Minute), 20, 50, 30))
	if out := handle(app, stale); out.Result != iotingest.ResultNotBound || !out.Done() {
		t.Errorf("stale samples of an unowned monitor: %+v", out)
	}
	if n := app.Count(`SELECT count(*) FROM telemetry_readings`); n != 1 {
		t.Errorf("%d readings stored, want 1", n)
	}
}

func TestTheNextOwnerDoesNotGetThePreviousOwnersLastMinutes(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	first := app.Client()
	first.SignIn("")
	handle(app, startup(serial, app.Clock.Now()))
	var bound apigen.BindResult
	bindByID(first, serial).OK(200).Into(&bound)

	app.Clock.Advance(30 * time.Minute)
	whileOwned := app.Clock.Now()
	app.Clock.Advance(time.Minute)
	first.Do(http.MethodDelete, "/devices/"+bound.Device.Id.String(), nil).OK(204)
	app.Clock.Advance(30 * time.Second)
	betweenOwners := app.Clock.Now()
	app.Clock.Advance(30 * time.Second)

	second := app.Client()
	second.SignIn("")
	handle(app, startup(serial, app.Clock.Now()))
	bindByID(second, serial).OK(200)

	// Both samples are within the ten minutes before the second binding, but the first was
	// taken while the monitor still stood in the previous owner's home.
	now := app.Clock.Now()
	late := packet(serial, now, "NORMAL_5M", sample(whileOwned, 19, 40, 20), sample(betweenOwners, 23, 60, 45))
	if out := handle(app, late); out.Accepted != 1 || out.Rejected != 1 {
		t.Fatalf("late packet: %+v", out)
	}
	if home := second.Home(); home.LatestReading == nil || *home.LatestReading.TemperatureC != 23 {
		t.Errorf("the new owner sees %+v", home.LatestReading)
	}
}

// fakeQueue hands out its messages once and records what the worker removes.
type fakeQueue struct {
	pending []iotingest.QueueMessage
	deleted map[string]bool
	drained context.CancelFunc
}

func (q *fakeQueue) Receive(ctx context.Context) ([]iotingest.QueueMessage, error) {
	if len(q.pending) == 0 {
		q.drained()
		return nil, ctx.Err()
	}
	out := q.pending
	q.pending = nil
	return out, nil
}

func (q *fakeQueue) Delete(_ context.Context, m iotingest.QueueMessage) error {
	q.deleted[m.ID] = true
	return nil
}

// What leaves the queue and what stays decides whether readings are lost, retried forever
// or looked at by a person.
func TestQueueWorkerKeepsWhatDeservesAnotherLook(t *testing.T) {
	app := plantieHardware(t)
	const serial, unowned = "Plantiemoji-000042", "Plantiemoji-000077"
	c := app.Client()
	c.SignIn("")
	handle(app, startup(serial, app.Clock.Now()))
	bindByID(c, serial).OK(200)
	app.Clock.Advance(10 * time.Minute)
	now := app.Clock.Now()

	good := packet(serial, now, "NORMAL_5M", sample(now, 23, 60, 45))
	message := func(id string, payload map[string]any) iotingest.QueueMessage {
		return iotingest.QueueMessage{ID: id, Receipt: "r-" + id, Body: string(queued(app, payload))}
	}
	ctx, cancel := context.WithCancel(context.Background())
	queue := &fakeQueue{deleted: map[string]bool{}, drained: cancel, pending: []iotingest.QueueMessage{
		message("stored", good),
		message("duplicate", good),
		message("event", map[string]any{"id": serial, "type": "event", "ts": now.Unix()}),
		message("status", startup(serial, now)),
		message("unowned-fresh", packet(unowned, now, "NORMAL_5M", sample(now, 22, 55, 40))),
		message("unowned-stale", packet(unowned, now, "ECO_60M", sample(now.Add(-30*time.Minute), 22, 55, 40))),
		{ID: "not-json", Receipt: "r", Body: "temperature=23"},
		message("future", packet(serial, now.Add(time.Hour), "NORMAL_5M", sample(now.Add(time.Hour), 23, 60, 45))),
	}}
	worker := &iotingest.Worker{Queue: queue, Handler: app.Server.IoT.Handler(), Log: app.Server.Deps.Log, ErrorSleep: time.Millisecond}
	worker.Run(ctx)

	for id, want := range map[string]bool{
		"stored": true, "duplicate": true, "event": true, "status": true, "unowned-stale": true,
		"unowned-fresh": false, // comes back in a few minutes, when it may have an owner
		"not-json":      false, // left for the dead-letter queue
		"future":        false,
	} {
		if queue.deleted[id] != want {
			t.Errorf("message %q: removed from the queue = %v, want %v", id, queue.deleted[id], want)
		}
	}
	if n := app.Count(`SELECT count(*) FROM telemetry_readings`); n != 1 {
		t.Errorf("%d readings stored, want 1", n)
	}
}
