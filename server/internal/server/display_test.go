package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

// What the server sends to a monitor: the face on its screen. These tests play the monitor
// against the stand-in for AWS IoT (testkit.App.Cloud).

const theFace = "PE-1B5F244A" // the face the packets of iot_test.go report

// faced changes what a packet says about the face and the power supply.
func faced(p map[string]any, faceID, power string) map[string]any {
	p["power_mode"] = power
	if faceID == "" {
		delete(p, "sub_device")
	} else {
		p["sub_device"] = map[string]any{"id": faceID, "mac": "AA:BB:CC:DD:EE:FF", "battery": 88, "software_version": "1.0.3"}
	}
	return p
}

// owned switches a monitor on and binds it to a new account.
func owned(app *testkit.App, serial string) (*testkit.Client, apigen.BindResult) {
	app.T.Helper()
	c := app.Client()
	c.SignIn("")
	handle(app, startup(serial, app.Clock.Now()))
	var bind apigen.BindResult
	bindByID(c, serial).OK(200).Into(&bind)
	return c, bind
}

// report sends one packet with one sample taken now.
func report(app *testkit.App, serial, faceID, power string, temperature, humidity, soil float64) {
	app.T.Helper()
	now := app.Clock.Now()
	handle(app, faced(packet(serial, now, "NORMAL_5M", sample(now, temperature, humidity, soil)), faceID, power))
}

func deliver(app *testkit.App) int {
	app.T.Helper()
	n, err := app.Server.Display.DeliverDue(context.Background(), 100)
	if err != nil {
		app.T.Fatalf("deliver: %v", err)
	}
	return n
}

func syncShadows(app *testkit.App) int {
	app.T.Helper()
	n, err := app.Server.Display.SyncShadows(context.Background(), 100)
	if err != nil {
		app.T.Fatalf("shadows: %v", err)
	}
	return n
}

// received is what a connected monitor got on its display topic.
func received(app *testkit.App, serial string) []display.Command {
	app.T.Helper()
	var out []display.Command
	published, err := app.Cloud.Published(context.Background(), display.DisplayTopic(app.Cfg.IoTTopicPrefix, serial), 0)
	if err != nil {
		app.T.Fatal(err)
	}
	for _, m := range published {
		var cmd display.Command
		if err := json.Unmarshal(m.Payload, &cmd); err != nil {
			app.T.Fatal(err)
		}
		out = append(out, cmd)
	}
	return out
}

// ack is what the monitor publishes after a command, as it arrives from the queue.
func ack(app *testkit.App, cmd display.Command, status string, code any) []byte {
	raw, err := json.Marshal(map[string]any{
		"schema_version": "t5.display-ack.v1", "type": "display_ack", "id": cmd.DeviceID, "binding_epoch": cmd.BindingEpoch,
		"revision": cmd.Revision, "sub_device_id": cmd.SubDeviceID, "status": status, "ts": app.Clock.Now().Unix(), "error_code": code,
		"topic_device_id": cmd.DeviceID, "mqtt_client_id": cmd.DeviceID,
		"mqtt_topic": display.AckTopic(app.Cfg.IoTTopicPrefix, cmd.DeviceID),
	})
	if err != nil {
		app.T.Fatal(err)
	}
	return raw
}

func acknowledge(app *testkit.App, body []byte) string {
	app.T.Helper()
	out, err := app.Server.Display.HandleAck(context.Background(), body)
	if err != nil {
		app.T.Fatalf("acknowledgement: %v", err)
	}
	return out.Result
}

func delivery(app *testkit.App, deviceID uuid.UUID) db.DisplayDelivery {
	app.T.Helper()
	row, err := app.DB.Q().GetDisplayDelivery(context.Background(), deviceID)
	if err != nil {
		app.T.Fatalf("delivery row: %v", err)
	}
	return row
}

func theDevice(c *testkit.Client) apigen.Device {
	var list apigen.DeviceList
	c.Do(http.MethodGet, "/devices", nil).OK(200).Into(&list)
	if len(list.Items) != 1 {
		panic("the account does not have exactly one device")
	}
	return list.Items[0]
}

func TestAPluggedInMonitorIsSentItsFaceAndAcknowledges(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	c, bind := owned(app, serial)
	if theDevice(c).Display != nil {
		t.Fatal("a face before the monitor reported anything")
	}

	// A good reading at ten in the morning: the plant is happy, and so is its face.
	report(app, serial, theFace, "active", 24.1, 60, 45)
	shown := theDevice(c).Display
	if shown == nil || shown.FaceId != theFace || shown.Revision != 1 || shown.Code != "happy" || shown.BleCommand != "emoji-happy.gif" ||
		shown.PowerMode != "active" || shown.Emoji == "" {
		t.Fatalf("display after the first reading = %+v", shown)
	}
	if home := c.Home(); home.Mood.Code != shown.Code || home.Device.Display == nil {
		t.Errorf("the app shows %s, the face %s", home.Mood.Code, shown.Code)
	}

	// The command goes out on the monitor's display topic, in plantie's format.
	if n := deliver(app); n != 1 {
		t.Fatalf("deliveries handled = %d", n)
	}
	got := received(app, serial)
	want := display.Command{SchemaVersion: "t5.display.v1", Type: "display", DeviceID: serial, BindingEpoch: shown.Epoch.String(),
		Revision: 1, SubDeviceID: theFace, Emoji: "happy", BLECommand: "emoji-happy.gif", CreatedAt: shown.UpdatedAt.Unix()}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("received %+v, want %+v", got, want)
	}
	// Published is not shown: the delivery waits for the monitor.
	if row := delivery(app, bind.Device.Id); row.Status != display.DeliveryWaiting || row.Attempts != 1 {
		t.Fatalf("after publishing: %+v", row)
	}
	if n := deliver(app); n != 0 || len(received(app, serial)) != 1 {
		t.Error("published again while waiting for the acknowledgement")
	}
	if res := acknowledge(app, ack(app, got[0], "gatt_written", nil)); res != display.AckResultSucceeded {
		t.Fatalf("acknowledgement: %s", res)
	}
	if row := delivery(app, bind.Device.Id); row.Status != display.DeliverySucceeded || row.AckedAt == nil {
		t.Errorf("after the acknowledgement: %+v", row)
	}
	// The queue delivers at least once.
	if res := acknowledge(app, ack(app, got[0], "gatt_written", nil)); res != display.AckResultDuplicate {
		t.Errorf("the same acknowledgement again: %s", res)
	}

	// The soil dries out: another emoji is another revision.
	app.Clock.Advance(5 * time.Minute)
	report(app, serial, theFace, "active", 24.1, 60, 9)
	if d := theDevice(c).Display; d.Code != "thirsty" || d.Revision != 2 || d.Epoch != shown.Epoch {
		t.Fatalf("after the soil dried out: %+v", d)
	}
	deliver(app)
	got = received(app, serial)
	if len(got) != 2 || got[1].Emoji != "thirsty" || got[1].Revision != 2 || got[1].BLECommand != "emoji-thirsty.gif" {
		t.Fatalf("second command: %+v", got)
	}
	// An acknowledgement of the command before it changes nothing now.
	if res := acknowledge(app, ack(app, got[0], "gatt_written", nil)); res != display.AckResultIgnored {
		t.Errorf("acknowledgement of a superseded command: %s", res)
	}
	// The monitor could not reach its face.
	if res := acknowledge(app, ack(app, got[1], "failed", "BLE_TIMEOUT")); res != display.AckResultFailed {
		t.Errorf("failed acknowledgement: %s", res)
	}
	if row := delivery(app, bind.Device.Id); row.Status != display.DeliveryFailed || row.LastError == nil || !strings.Contains(*row.LastError, "BLE_TIMEOUT") {
		t.Errorf("after a failed acknowledgement: %+v", row)
	}

	// Nothing changed, but the monitor reported again: it is sent the current command once
	// more, because the broker keeps nothing for a monitor that was away. Same revision.
	app.Clock.Advance(5 * time.Minute)
	report(app, serial, theFace, "active", 24.0, 60, 9)
	deliver(app)
	if got = received(app, serial); len(got) != 3 || got[2].Revision != 2 || got[2].Emoji != "thirsty" {
		t.Fatalf("after another report: %+v", got)
	}
	acknowledge(app, ack(app, got[2], "gatt_written", nil))

	// A report without a usable value: the face keeps what it has.
	app.Clock.Advance(5 * time.Minute)
	blind := sample(app.Clock.Now(), 24, 60, 45)
	blind["quality"] = map[string]any{"temperature": "read_failed", "humidity": "read_failed", "soil": "read_failed", "light": "read_failed"}
	handle(app, faced(packet(serial, app.Clock.Now(), "NORMAL_5M", blind), theFace, "active"))
	if d := theDevice(c).Display; d == nil || d.Code != "thirsty" || d.Revision != 2 {
		t.Errorf("after a report without values: %+v", d)
	}
}

func TestDisplayMessagesAreRetriedAndGivenUp(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	_, bind := owned(app, serial)
	report(app, serial, theFace, "active", 24.1, 60, 45)

	// The broker cannot be reached: tried again after a pause, not at once.
	app.Cloud.FailPublishes(1)
	deliver(app)
	if row := delivery(app, bind.Device.Id); row.Status != display.DeliveryPending || row.Attempts != 1 || row.LastError == nil {
		t.Fatalf("after a failed publish: %+v", row)
	}
	if deliver(app) != 0 || len(received(app, serial)) != 0 {
		t.Fatal("retried without waiting")
	}
	app.Clock.Advance(app.Cfg.DisplayRetry)
	deliver(app)
	if len(received(app, serial)) != 1 {
		t.Fatal("not published after the pause")
	}

	// The monitor stays silent: published again when the wait is over, as often as allowed,
	// then given up. (The attempt that failed counts.)
	app.Clock.Advance(app.Cfg.DisplayAckTimeout)
	deliver(app)
	if n := len(received(app, serial)); n != 2 {
		t.Fatalf("publishes after one silent wait = %d", n)
	}
	app.Clock.Advance(app.Cfg.DisplayAckTimeout)
	deliver(app)
	row := delivery(app, bind.Device.Id)
	if n := len(received(app, serial)); n != 2 || row.Status != display.DeliveryFailed || row.LastError == nil ||
		!strings.Contains(*row.LastError, "did not acknowledge") {
		t.Fatalf("after the last wait: %d publishes, %+v", n, row)
	}

	// The next report starts afresh.
	app.Clock.Advance(5 * time.Minute)
	report(app, serial, theFace, "active", 24.1, 60, 45)
	deliver(app)
	got := received(app, serial)
	if row := delivery(app, bind.Device.Id); len(got) != 3 || row.Status != display.DeliveryWaiting || row.Attempts != 1 {
		t.Fatalf("after the next report: %d publishes, %+v", len(got), row)
	}

	// Acknowledgements that are not about this command, or contradict themselves.
	last := got[len(got)-1]
	wrongFace := last
	wrongFace.SubDeviceID = "PE-OTHER"
	var bad *display.InvalidError
	if _, err := app.Server.Display.HandleAck(context.Background(), ack(app, wrongFace, "gatt_written", nil)); !errors.As(err, &bad) {
		t.Errorf("acknowledgement for another face: %v", err)
	}
	otherEpoch := last
	otherEpoch.BindingEpoch = uuid.NewString()
	if res := acknowledge(app, ack(app, otherEpoch, "gatt_written", nil)); res != display.AckResultIgnored {
		t.Errorf("acknowledgement from another epoch: %s", res)
	}
	stranger := last
	stranger.DeviceID = "Plantiemoji-999999"
	if res := acknowledge(app, ack(app, stranger, "gatt_written", nil)); res != display.AckResultIgnored {
		t.Errorf("acknowledgement from an unknown monitor: %s", res)
	}
	if res := acknowledge(app, ack(app, last, "gatt_written", nil)); res != display.AckResultSucceeded {
		t.Fatalf("acknowledgement: %s", res)
	}
	if _, err := app.Server.Display.HandleAck(context.Background(), ack(app, last, "failed", "BLE_TIMEOUT")); !errors.As(err, &bad) {
		t.Errorf("a contradicting acknowledgement: %v", err)
	}
	if row := delivery(app, bind.Device.Id); row.Status != display.DeliverySucceeded {
		t.Errorf("the contradiction changed the delivery: %+v", row)
	}
}

// The face is an accessory: it can be taken off, put on another monitor, even one that
// belongs to someone else. Only the screen moves.
func TestAFaceCanBeMovedBetweenMonitors(t *testing.T) {
	app := plantieHardware(t)
	const first, second = "Plantiemoji-000042", "Plantiemoji-000043"
	a, bindA := owned(app, first)
	b, _ := owned(app, second)

	report(app, first, theFace, "active", 24.1, 60, 45)
	deliver(app)
	before := *theDevice(a).Display
	if theDevice(b).Display != nil {
		t.Fatal("the second monitor has a face it never reported")
	}

	// The face is now on the second monitor, whose plant is thirsty.
	app.Clock.Advance(5 * time.Minute)
	movedAt := app.Clock.Now()
	report(app, second, theFace, "active", 24.1, 60, 9)
	after := theDevice(b).Display
	if after == nil || after.FaceId != theFace || after.Code != "thirsty" || after.Epoch == before.Epoch || after.Revision != before.Revision+1 {
		t.Fatalf("on the second monitor: %+v (before: %+v)", after, before)
	}
	if d := theDevice(a).Display; d != nil {
		t.Errorf("the first monitor still claims the face: %+v", d)
	}
	// What was on its way to the first monitor is not sent again, and nothing new is.
	if row := delivery(app, bindA.Device.Id); row.Status != display.DeliveryFailed {
		t.Errorf("delivery to the first monitor: %+v", row)
	}
	sentToFirst := len(received(app, first))
	deliver(app)
	if len(received(app, first)) != sentToFirst || len(received(app, second)) != 1 {
		t.Errorf("after the move: %d to the first, %d to the second", len(received(app, first)), len(received(app, second)))
	}

	// A packet the first monitor sent before the move arrives late: the face stays where it is.
	late := faced(packet(first, movedAt.Add(-time.Minute), "NORMAL_5M", sample(movedAt.Add(-time.Minute), 24.1, 60, 45)), theFace, "active")
	handle(app, late)
	if theDevice(a).Display != nil || theDevice(b).Display == nil {
		t.Error("a late packet brought the face back")
	}
	// The first monitor reports without a face, then gets a new one.
	app.Clock.Advance(5 * time.Minute)
	report(app, first, "", "active", 24.1, 60, 45)
	if theDevice(a).Display != nil {
		t.Error("a face on a monitor that reports none")
	}
	app.Clock.Advance(5 * time.Minute)
	report(app, first, "PE-NEW", "active", 24.1, 60, 45)
	if d := theDevice(a).Display; d == nil || d.FaceId != "PE-NEW" || d.Revision != 1 || d.Code != "happy" {
		t.Errorf("with a new face: %+v", d)
	}
}

// shadowOf reads the monitor's display shadow from the cloud.
func shadowOf(app *testkit.App, serial string) (desired, reported map[string]any) {
	app.T.Helper()
	doc, err := app.Cloud.Shadow(context.Background(), serial, app.Cfg.DisplayShadowName())
	if err != nil {
		app.T.Fatalf("shadow of %s: %v", serial, err)
	}
	desired, _ = doc.Desired["display"].(map[string]any)
	return desired, doc.Reported
}

// answer is the monitor writing to its shadow what it did with the document it read. A
// shadow merges what is written into what is there, so the monitor writes null for every
// field the document does not have (any more): otherwise an emoji from an earlier answer
// would stay in "reported" for ever.
func answer(app *testkit.App, serial string, desired map[string]any, status, code string) {
	app.T.Helper()
	result := map[string]any{"status": status, "error_code": code}
	for _, key := range []string{"revision", "device_id", "binding_id", "binding_epoch", "sub_device_id", "evaluated_ts"} {
		result[key] = desired[key]
	}
	echo := map[string]any{}
	for _, key := range []string{"schema_version", "device_id", "binding_id", "binding_epoch", "sub_device_id", "status", "emoji",
		"ble_command", "source_ts", "evaluated_ts", "evaluation_id", "result_kind", "revision"} {
		echo[key] = desired[key]
	}
	if err := app.Cloud.Report(context.Background(), serial, app.Cfg.DisplayShadowName(), map[string]any{"display": echo, "apply_result": result}); err != nil {
		app.T.Fatal(err)
	}
}

func shadowRow(app *testkit.App, deviceID uuid.UUID) db.DisplayShadow {
	app.T.Helper()
	row, err := app.DB.Q().GetDisplayShadow(context.Background(), deviceID)
	if err != nil {
		app.T.Fatalf("shadow row: %v", err)
	}
	return row
}

func TestAMonitorOnBatteryReadsItsFaceFromAShadow(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	c, bind := owned(app, serial)

	// It wakes up, reports and goes back to sleep: nothing can be sent to it.
	sentAt := app.Clock.Now()
	report(app, serial, theFace, "battery", 24.1, 60, 9)
	shown := theDevice(c).Display
	if shown == nil || shown.Code != "thirsty" || shown.PowerMode != "battery" {
		t.Fatalf("display = %+v", shown)
	}
	if deliver(app) != 0 || len(received(app, serial)) != 0 {
		t.Fatal("a display message was published to a sleeping monitor")
	}

	// The document it reads when it wakes up next.
	syncShadows(app)
	desired, _ := shadowOf(app, serial)
	want := map[string]any{
		"schema_version": "t5.display-shadow.v1", "device_id": serial, "status": "ready", "revision": float64(1),
		"binding_id": desired["binding_id"], "binding_epoch": shown.Epoch.String(), "sub_device_id": theFace,
		"emoji": "thirsty", "ble_command": "emoji-thirsty.gif", "result_kind": "calculated",
		"source_ts": float64(sentAt.Unix()), "evaluated_ts": float64(sentAt.Unix()), "evaluation_id": desired["evaluation_id"],
	}
	if len(desired) != len(want) {
		t.Fatalf("desired.display = %v", desired)
	}
	for k, v := range want {
		if desired[k] != v || v == nil {
			t.Errorf("desired.display.%s = %v, want %v", k, desired[k], v)
		}
	}
	if row := shadowRow(app, bind.Device.Id); row.Status != display.ShadowSaved || row.Revision != 1 || row.NextAttemptAt == nil {
		t.Fatalf("after writing: %+v", row)
	}
	// Nothing changed and the monitor has not answered: the cloud is left alone.
	app.Clock.Advance(app.Cfg.DisplayShadowConfirm)
	syncShadows(app)
	if d, _ := shadowOf(app, serial); d["revision"] != float64(1) {
		t.Errorf("rewritten without a change: %v", d)
	}

	// The monitor wrote it to the face and says so.
	answer(app, serial, desired, "written", "")
	app.Clock.Advance(app.Cfg.DisplayShadowConfirm)
	syncShadows(app)
	if row := shadowRow(app, bind.Device.Id); row.Status != display.ShadowWritten || row.ConfirmedAt == nil || row.NextAttemptAt != nil {
		t.Fatalf("after the monitor's answer: %+v", row)
	}

	// An hour later it reports a sample no mood can be worked out from: the document says
	// that this report was looked at, and that the face keeps what it shows.
	app.Clock.Advance(time.Hour)
	blind := sample(app.Clock.Now(), 24, 60, 45)
	blind["quality"] = map[string]any{"temperature": "read_failed", "humidity": "read_failed", "soil": "read_failed", "light": "read_failed"}
	handle(app, faced(packet(serial, app.Clock.Now(), "ECO_60M", blind), theFace, "battery"))
	syncShadows(app)
	desired, _ = shadowOf(app, serial)
	if desired["revision"] != float64(2) || desired["result_kind"] != "retained" || desired["emoji"] != "thirsty" ||
		desired["evaluated_ts"] != float64(app.Clock.Now().Unix()) || desired["source_ts"] != float64(sentAt.Unix()) {
		t.Fatalf("after a report without values: %v", desired)
	}
	// This time the monitor fails to write, and says why with a short code.
	answer(app, serial, desired, "failed", "ble_timeout")
	app.Clock.Advance(app.Cfg.DisplayShadowConfirm)
	syncShadows(app)
	row := shadowRow(app, bind.Device.Id)
	if row.Status != display.ShadowFailed || !strings.Contains(string(row.DeviceResult), `"error_code": "ble_timeout"`) && !strings.Contains(string(row.DeviceResult), `"error_code":"ble_timeout"`) {
		t.Fatalf("after a failed write: %s %s", row.Status, row.DeviceResult)
	}

	// Plugged in: from now on it is sent messages, and the shadow says there is nothing to read.
	app.Clock.Advance(5 * time.Minute)
	report(app, serial, theFace, "active", 24.1, 60, 45)
	syncShadows(app)
	desired, _ = shadowOf(app, serial)
	if desired["status"] != "inactive" || desired["emoji"] != nil || desired["sub_device_id"] != nil || desired["binding_id"] == nil {
		t.Fatalf("for a plugged-in monitor: %v", desired)
	}
	if deliver(app) != 1 || len(received(app, serial)) != 1 {
		t.Error("no display message after it was plugged in")
	}
	answer(app, serial, desired, "inactive", "")
	app.Clock.Advance(app.Cfg.DisplayShadowConfirm)
	syncShadows(app)
	if row := shadowRow(app, bind.Device.Id); row.Status != display.ShadowInactive {
		t.Errorf("after the monitor confirmed: %+v", row)
	}

	// The cloud is unreachable for a while: tried again later, and it catches up.
	app.Clock.Advance(time.Hour)
	app.Cloud.FailShadows(errors.New("simulated: timeout"))
	report(app, serial, theFace, "battery", 24.1, 60, 45)
	syncShadows(app)
	if row := shadowRow(app, bind.Device.Id); row.LastError == nil || row.NextAttemptAt == nil || row.Status != display.ShadowPending {
		t.Fatalf("while the cloud is away: %+v", row)
	}
	app.Cloud.FailShadows(nil)
	app.Clock.Advance(time.Minute)
	syncShadows(app)
	if d, _ := shadowOf(app, serial); d["status"] != "ready" || d["emoji"] != "happy" {
		t.Errorf("after the cloud came back: %v", d)
	}
}

// One owner's plant is never shown on a monitor that is not theirs any more.
func TestUnbindingClearsTheFace(t *testing.T) {
	app := plantieHardware(t)
	const serial = "Plantiemoji-000042"
	c, bind := owned(app, serial)
	report(app, serial, theFace, "battery", 24.1, 60, 9)
	syncShadows(app)
	app.Clock.Advance(5 * time.Minute)
	report(app, serial, theFace, "active", 24.1, 60, 9)
	sent := len(received(app, serial)) // the delivery is still pending

	c.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)
	if row := delivery(app, bind.Device.Id); row.Status != display.DeliveryFailed {
		t.Errorf("delivery after the unbind: %+v", row)
	}
	if deliver(app); len(received(app, serial)) != sent {
		t.Error("a display message went out after the unbind")
	}
	syncShadows(app)
	if d, _ := shadowOf(app, serial); d["status"] != "inactive" || d["emoji"] != nil || d["binding_id"] != nil {
		t.Errorf("shadow after the unbind: %v", d)
	}
	if n := app.Count(`SELECT count(*) FROM face_displays WHERE binding_id IS NOT NULL OR plant_id IS NOT NULL`); n != 0 {
		t.Errorf("%d displays still point at the former owner's plant", n)
	}

	// The next owner starts with nothing: no face in the API, nothing to send, until the
	// monitor reports for them. The revision goes on, so the monitor cannot mistake the
	// new command for one it has shown.
	app.Clock.Advance(time.Minute)
	next := app.Client()
	next.SignIn("")
	handle(app, startup(serial, app.Clock.Now()))
	bindByID(next, serial).OK(200)
	if theDevice(next).Display != nil {
		t.Fatal("the next owner sees a face left over from the previous one")
	}
	syncShadows(app)
	if d, _ := shadowOf(app, serial); d["status"] != "inactive" || d["emoji"] != nil || d["binding_id"] == nil {
		t.Errorf("shadow for the next owner before any report: %v", d)
	}
	app.Clock.Advance(5 * time.Minute)
	report(app, serial, theFace, "active", 24.1, 60, 45)
	if d := theDevice(next).Display; d == nil || d.Code != "happy" || d.Revision != 2 {
		t.Errorf("the next owner's face: %+v", d)
	}
	deliver(app)
	if got := received(app, serial); len(got) != sent+1 || got[len(got)-1].Emoji != "happy" {
		t.Errorf("sent to the next owner's monitor: %+v", got)
	}

	// Erasing the first account leaves no trace of it here either.
	c.Do(http.MethodPost, "/me/deletion", nil)
	app.Clock.Advance(8 * 24 * time.Hour)
	app.Sweep("purge_accounts")
	if n := app.Count(`SELECT count(*) FROM device_faces WHERE binding_id IS NOT NULL AND binding_id NOT IN (SELECT id FROM device_bindings)`); n != 0 {
		t.Errorf("%d face rows point at a binding that is gone", n)
	}
}
