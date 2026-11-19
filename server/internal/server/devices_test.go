package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

// PRD acceptance 1: fresh install, bind, +100 points, data on the home screen.
func TestBindAwardsPointsOnceAndShowsHome(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")

	if home := c.Home(); home.BindingState != "unbound" || home.Device != nil || len(home.Metrics) != 0 {
		t.Fatalf("home before binding = %+v", home)
	}

	dev := app.NewDevice()
	bind := c.Bind(dev)
	if bind.AlreadyBound || bind.PointsAwarded != 100 || bind.PointsBalance != 100 {
		t.Errorf("first bind: %+v", bind)
	}
	if bind.Device.Serial != dev.Device.Serial || bind.Device.Name != "My monitor" || bind.Device.ReportIntervalMin != 10 || bind.Device.Online {
		t.Errorf("bound device = %+v", bind.Device)
	}
	if bind.Plant.Name != "My plant" || bind.Plant.SpeciesKey != "generic" || bind.Plant.SpeciesName != "Other / not sure" {
		t.Errorf("default plant = %+v", bind.Plant)
	}
	if !bind.Plant.WateringReminder.Enabled || bind.Plant.WateringReminder.TimeLocal != "09:00" || bind.Plant.WateringReminder.NextAt == nil {
		t.Errorf("watering reminder = %+v", bind.Plant.WateringReminder)
	}

	// Binding the same device again is harmless and awards nothing.
	again := c.Bind(dev)
	if !again.AlreadyBound || again.PointsAwarded != 0 || again.PointsBalance != 100 {
		t.Errorf("repeated bind: %+v", again)
	}

	// Home right after binding: bound, no data yet.
	home := c.Home()
	if home.BindingState != "bound" || home.Mood == nil || home.Mood.State != "no_data" || home.LatestReading != nil || home.PointsBalance != 100 {
		t.Errorf("home after binding = %+v mood=%+v", home, home.Mood)
	}
	if home.RefreshAfterS != 600 {
		t.Errorf("refresh_after_s = %d", home.RefreshAfterS)
	}

	// The first reading shows up with a status.
	res := c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 24.1, 45, 38))
	if res.Accepted != 1 || res.Desired.ReportIntervalMin != 10 {
		t.Errorf("upload = %+v", res)
	}
	home = c.Home()
	if home.LatestReading == nil || *home.LatestReading.TemperatureC != 24.1 || !home.Device.Online || home.Mood.State != "ok" || home.Mood.Code != "happy" {
		t.Errorf("home with data: reading=%+v device=%+v mood=%+v", home.LatestReading, home.Device, home.Mood)
	}
	if *home.Device.BatteryPct != 86 || home.Device.Signal != "strong" || *home.Device.FirmwareVersion != "2.1.4" {
		t.Errorf("device status = %+v", home.Device)
	}

	// The ledger shows the award, with its expiry twelve months on.
	var page apigen.PointsPage
	c.Do(http.MethodGet, "/points", nil).OK(200).Into(&page)
	if page.Balance != 100 || len(page.Items) != 1 || page.Items[0].Reason != "first_bind" || page.Items[0].Title != "Device binding bonus" {
		t.Fatalf("points = %+v", page)
	}
	if want := testkit.Start.AddDate(0, 12, 0); page.Items[0].ExpiresAt == nil || !page.Items[0].ExpiresAt.Equal(want) {
		t.Errorf("points expire at %v, want %v", page.Items[0].ExpiresAt, want)
	}
	if app.Count(`SELECT count(*) FROM events WHERE name = 'device_bound'`) != 1 {
		t.Error("device_bound event missing")
	}
}

func TestBindNeedsProofAndHidesWhoOwnsADevice(t *testing.T) {
	app := testkit.NewApp(t)
	_, _, dev := app.Owner()

	stranger := app.Client()
	stranger.SignIn("")

	// Unknown serial and wrong code are indistinguishable, also for a device someone owns.
	stranger.TryBind("PEMDOESNOTEXIST", "whatever-code").Fails(403, "bind_proof_invalid")
	stranger.TryBind(dev.Device.Serial, "wrong-code-1234").Fails(403, "bind_proof_invalid")
	stranger.Do(http.MethodPost, "/devices", map[string]any{"serial": dev.Device.Serial}).Fails(403, "bind_proof_invalid")

	// Only with the proof does the caller learn that it is taken (PRD FR-1).
	stranger.TryBind(dev.Device.Serial, dev.ClaimCode).Fails(409, "device_bound_elsewhere")
	if app.Count(`SELECT count(*) FROM events WHERE name = 'device_bind_failed'`) != 4 {
		t.Errorf("failed binds recorded: %d, want 4", app.Count(`SELECT count(*) FROM events WHERE name = 'device_bind_failed'`))
	}

	// Another account cannot see or touch the device.
	stranger.Do(http.MethodGet, "/devices/"+dev.Device.ID.String(), nil).Fails(404, "not_found")
	stranger.Do(http.MethodDelete, "/devices/"+dev.Device.ID.String(), nil).Fails(404, "not_found")
	stranger.Do(http.MethodPost, "/devices/"+dev.Device.ID.String()+"/readings", map[string]any{"readings": []any{}}).Fails(404, "not_found")
}

func TestOneDevicePerAccountAndOneAccountPerDevice(t *testing.T) {
	app := testkit.NewApp(t)

	// Two accounts race for one device: exactly one wins.
	dev := app.NewDevice()
	a, b := app.Client(), app.Client()
	a.SignIn("")
	b.SignIn("")
	results := testkit.Parallel(2, func(i int) *testkit.Response {
		c := []*testkit.Client{a, b}[i]
		res, _ := c.Try(http.MethodPost, "/devices", map[string]any{"serial": dev.Device.Serial, "claim_code": dev.ClaimCode})
		return res
	})
	codes := []string{results[0].Code(), results[1].Code()}
	if !(codes[0] == "" && codes[1] == "device_bound_elsewhere") && !(codes[1] == "" && codes[0] == "device_bound_elsewhere") {
		t.Fatalf("two accounts binding one device: %v", codes)
	}
	if app.Count(`SELECT count(*) FROM device_bindings WHERE device_id = $1 AND unbound_at IS NULL`, dev.Device.ID) != 1 {
		t.Error("device has more than one active binding")
	}

	// One account races for two devices: the release supports one (PRD FR-5).
	c := app.Client()
	c.SignIn("")
	d1, d2 := app.NewDevice(), app.NewDevice()
	results = testkit.Parallel(2, func(i int) *testkit.Response {
		d := []string{d1.Device.Serial, d2.Device.Serial}[i]
		code := []string{d1.ClaimCode, d2.ClaimCode}[i]
		res, _ := c.Try(http.MethodPost, "/devices", map[string]any{"serial": d, "claim_code": code})
		return res
	})
	codes = []string{results[0].Code(), results[1].Code()}
	if !(codes[0] == "" && codes[1] == "device_limit_reached") && !(codes[1] == "" && codes[0] == "device_limit_reached") {
		t.Fatalf("one account binding two devices: %v", codes)
	}
	if app.Count(`SELECT count(*) FROM points_ledger WHERE user_id = $1`, c.UserID) != 1 {
		t.Error("bind bonus awarded more or less than once")
	}
}

// The bind bonus cannot be farmed by passing one monitor between accounts, and a new owner
// never sees the previous owner's data.
func TestSecondHandDeviceEarnsNothingAndStartsEmpty(t *testing.T) {
	app := testkit.NewApp(t)
	first, bind, dev := app.Owner()
	first.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)

	second := app.Client()
	second.SignIn("")
	res := second.Bind(dev)
	if res.PointsAwarded != 0 || res.PointsBalance != 0 {
		t.Errorf("second-hand bind awarded %d points", res.PointsAwarded)
	}
	if res.Plant.Id == bind.Plant.Id {
		t.Error("the new owner got the previous owner's plant")
	}
	home := second.Home()
	if home.LatestReading != nil || home.Mood.State != "no_data" || home.Device.Online || home.Device.LastSeenAt != nil {
		t.Errorf("new owner sees earlier data: reading=%+v device=%+v", home.LatestReading, home.Device)
	}
	var page apigen.ReadingPage
	second.Do(http.MethodGet, "/plants/"+res.Plant.Id.String()+"/readings", nil).OK(200).Into(&page)
	if len(page.Items) != 0 {
		t.Errorf("new owner can list %d earlier readings", len(page.Items))
	}

	// The first owner binding a different, new device: the account already had its bonus.
	other := app.NewDevice()
	if r := first.Bind(other); r.PointsAwarded != 0 || r.PointsBalance != 100 {
		t.Errorf("second device of the same account: %+v", r)
	}
}

func TestRenameAndReportInterval(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	path := "/devices/" + bind.Device.Id.String()

	var dev apigen.Device
	c.Do(http.MethodPatch, path, map[string]any{"name": " Living Room Monitor"}).OK(200).Into(&dev)
	if dev.Name != "Living Room Monitor" {
		t.Errorf("name = %q", dev.Name)
	}
	// PRD FR-5: at most 20 characters, counted in characters, not bytes.
	c.Do(http.MethodPatch, path, map[string]any{"name": strings.Repeat("字", 20)}).OK(200)
	c.Do(http.MethodPatch, path, map[string]any{"name": strings.Repeat("字", 21)}).Fails(422, "invalid_request")
	c.Do(http.MethodPatch, path, map[string]any{"name": "    "}).Fails(422, "invalid_request")

	c.Do(http.MethodPatch, path, map[string]any{"report_interval_min": 30}).OK(200).Into(&dev)
	if dev.ReportIntervalMin != 30 {
		t.Errorf("interval = %d", dev.ReportIntervalMin)
	}
	c.Do(http.MethodPatch, path, map[string]any{"report_interval_min": 15}).Fails(422, "invalid_request")

	// The wanted interval is handed to the uploader, and the home poll follows it.
	app.Clock.Advance(10 * time.Minute)
	if res := c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 22, 50, 40)); res.Desired.ReportIntervalMin != 30 {
		t.Errorf("desired interval = %d", res.Desired.ReportIntervalMin)
	}
	if home := c.Home(); home.RefreshAfterS != 1800 {
		t.Errorf("refresh_after_s = %d", home.RefreshAfterS)
	}

	var list apigen.DeviceList
	c.Do(http.MethodGet, "/devices", nil).OK(200).Into(&list)
	if len(list.Items) != 1 || list.Items[0].Id != bind.Device.Id {
		t.Errorf("device list = %+v", list.Items)
	}
}

// PRD acceptance 7 (data half): after unbinding nothing is readable; the prototype's
// promise that re-binding within 30 days brings the data back also holds.
func TestUnbindHidesDataAndRebindRestoresIt(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, dev := app.Owner()
	plantPath := "/plants/" + bind.Plant.Id.String()
	c.Do(http.MethodPatch, "/devices/"+bind.Device.Id.String(), map[string]any{"name": "Balcony", "report_interval_min": 60}).OK(200)
	c.Do(http.MethodPatch, plantPath, map[string]any{"name": "Cactus Green", "species_key": "cactus"}).OK(200)

	c.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)

	if home := c.Home(); home.BindingState != "unbound" || home.Plant != nil || home.LatestReading != nil {
		t.Errorf("home after unbind = %+v", home)
	}
	c.Do(http.MethodGet, plantPath, nil).Fails(404, "not_found")
	c.Do(http.MethodGet, plantPath+"/history?range=24h", nil).Fails(404, "not_found")
	c.Do(http.MethodGet, plantPath+"/readings", nil).Fails(404, "not_found")
	var plants apigen.PlantList
	c.Do(http.MethodGet, "/plants", nil).OK(200).Into(&plants)
	if len(plants.Items) != 0 {
		t.Errorf("plants after unbind = %+v", plants.Items)
	}
	// Uploads for the unbound device are refused on both paths.
	c.Do(http.MethodPost, "/devices/"+bind.Device.Id.String()+"/readings", map[string]any{"readings": []any{}}).Fails(404, "not_found")
	c.Header.Set("X-Device-Key", dev.IngestKey)
	c.Do(http.MethodPost, "/ingest/devices/"+dev.Device.Serial+"/readings", map[string]any{"readings": []any{}}).Fails(409, "device_not_bound")
	c.Header.Del("X-Device-Key")

	// Ten days later the same account binds it again: plant, history and settings return.
	app.Clock.Advance(10 * 24 * time.Hour)
	c.Refresh()
	again := c.Bind(dev)
	if again.Plant.Id != bind.Plant.Id || again.Plant.Name != "Cactus Green" || again.Plant.SpeciesKey != "cactus" {
		t.Errorf("restored plant = %+v", again.Plant)
	}
	if again.Device.Name != "Balcony" || again.Device.ReportIntervalMin != 60 || again.PointsAwarded != 0 {
		t.Errorf("restored device = %+v, points %d", again.Device, again.PointsAwarded)
	}
	var page apigen.ReadingPage
	c.Do(http.MethodGet, plantPath+"/readings", nil).OK(200).Into(&page)
	if len(page.Items) != 1 {
		t.Errorf("restored history has %d readings, want 1", len(page.Items))
	}

	// Unbound again and left alone: the sweep removes everything after the retention period.
	c.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)
	app.Clock.Advance(29 * 24 * time.Hour)
	app.Sweep(server.SweepPurgePlants)
	c.Refresh()
	if app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id) != 1 {
		t.Error("readings removed before the retention period ended")
	}
	app.Clock.Advance(2 * 24 * time.Hour)
	c.Refresh()
	app.Sweep(server.SweepPurgePlants)
	for _, table := range []string{"telemetry_readings WHERE plant_id", "plants WHERE id", "device_bindings WHERE plant_id"} {
		if n := app.Count(`SELECT count(*) FROM `+table+` = $1`, bind.Plant.Id); n != 0 {
			t.Errorf("%s: %d rows left after purge", table, n)
		}
	}
	// A bind after the purge starts with a fresh plant.
	if fresh := c.Bind(dev); fresh.Plant.Id == bind.Plant.Id || fresh.Plant.Name != "My plant" {
		t.Errorf("plant after purge = %+v", fresh.Plant)
	}
}

// With UNBIND_RETENTION_DAYS=0 the PRD's literal wording applies: data is deleted at once.
func TestUnbindWithoutRetentionDeletesImmediately(t *testing.T) {
	app := testkit.NewApp(t, testkit.WithConfig(func(cfg *config.Config) { cfg.UnbindRetentionDays = 0 }))
	c, bind, dev := app.Owner()
	c.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)
	if n := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id); n != 0 {
		t.Errorf("%d readings left", n)
	}
	if again := c.Bind(dev); again.Plant.Id == bind.Plant.Id {
		t.Error("plant survived an unbind without retention")
	}
}

func TestPlantProfileAndSpecies(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	path := "/plants/" + bind.Plant.Id.String()

	var species apigen.SpeciesList
	c.Do(http.MethodGet, "/species", nil).OK(200).Into(&species)
	if len(species.Items) != 18 || species.Items[0].Key != "generic" {
		t.Fatalf("species: %d items, first %q", len(species.Items), species.Items[0].Key)
	}
	c.Lang = "de"
	c.Do(http.MethodGet, "/species?q=kakt", nil).OK(200).Into(&species)
	if len(species.Items) != 1 || species.Items[0].Name != "Kaktus" || species.Items[0].SoilMoisturePct.IdealMax != 35 {
		t.Errorf("German search for kakt: %+v", species.Items)
	}
	c.Lang = "en"

	var p apigen.Plant
	c.Do(http.MethodPatch, path, map[string]any{
		"name": "Cactus Green", "location": "Living Room", "species_key": "cactus",
		"watering_reminder_time": "07:30",
	}).OK(200).Into(&p)
	if p.Name != "Cactus Green" || *p.Location != "Living Room" || p.SpeciesName != "Cactus" || p.WateringReminder.TimeLocal != "07:30" {
		t.Errorf("plant = %+v", p)
	}
	if p.DeviceId == nil || *p.DeviceId != bind.Device.Id {
		t.Errorf("device_id = %v", p.DeviceId)
	}
	// Clearing the location, switching the reminder off. (A fresh struct: absent fields
	// mean "no value" in this API and would not overwrite the previous decode.)
	var cleared apigen.Plant
	c.Do(http.MethodPatch, path, map[string]any{"location": "", "watering_reminder_enabled": false}).OK(200).Into(&cleared)
	if cleared.Location != nil || cleared.WateringReminder.Enabled || cleared.WateringReminder.NextAt != nil {
		t.Errorf("plant after clearing = %+v", cleared)
	}
	c.Do(http.MethodPatch, path, map[string]any{"species_key": "triffid"}).Fails(422, "invalid_request")
	c.Do(http.MethodPatch, path, map[string]any{"watering_reminder_time": "25:00"}).Fails(422, "invalid_request")

	// The species changes how the same reading is judged: 45% soil is ideal for a generic
	// plant and too wet for a cactus.
	home := c.Home()
	for _, m := range home.Metrics {
		if m.Key == "soil_moisture" && (m.Level != "high" || m.Label != "Wet" || m.Range.IdealMax != 35) {
			t.Errorf("soil metric for a cactus = %+v", m)
		}
	}
	if home.Mood.Code != "drowned" || home.Mood.Severity != "warning" {
		t.Errorf("mood for a cactus at 45%% soil = %+v", home.Mood)
	}
}
