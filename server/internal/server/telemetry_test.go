package server_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

func TestIngestJudgesEachReadingAndIsIdempotent(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")
	dev := app.NewDevice()
	bind := c.Bind(dev)

	app.Clock.Advance(20 * time.Minute)
	now := app.Clock.Now()
	batch := []map[string]any{
		testkit.R(now.Add(-10*time.Minute), 22.5, 50, 40),               // 0 ok
		testkit.R(now, 23, 51, 39),                                      // 1 ok
		testkit.R(now.Add(6*time.Minute), 23, 51, 39),                   // 2 in the future (tolerance 5 min)
		testkit.R(now.Add(-31*24*time.Hour), 23, 51, 39),                // 3 older than 30 days
		testkit.R(now.Add(-45*time.Minute), 23, 51, 39),                 // 4 well before the bind (more than the ten minutes that are kept)
		{"measured_at": now.Add(-5 * time.Minute).Format(time.RFC3339)}, // 5 no values
		testkit.R(now.Add(-4*time.Minute), 140, 51, 39),                 // 6 impossible temperature
		testkit.R(now.Add(-3*time.Minute), 23, 101, 39),                 // 7 impossible humidity
		testkit.R(now, 30, 60, 60),                                      // 8 same instant as item 1
		{"measured_at": now.Add(-2 * time.Minute).Format(time.RFC3339), "soil_moisture_pct": 33.3, "battery_pct": -1, "light_lux": 120}, // 9 ok, soil only
		testkit.R(now.Add(3*time.Minute), 23, 51, 38), // 10 ok: within the clock tolerance
	}
	res := c.Upload(bind.Device.Id, batch...)
	if res.Accepted != 4 || res.Duplicates != 0 {
		t.Fatalf("accepted %d duplicates %d, want 4 and 0; rejected %+v", res.Accepted, res.Duplicates, res.Rejected)
	}
	want := map[int32]string{2: "in_future", 3: "too_old", 4: "before_binding", 5: "empty", 6: "out_of_range", 7: "out_of_range", 8: "duplicate_in_batch"}
	if len(res.Rejected) != len(want) {
		t.Fatalf("rejected = %+v", res.Rejected)
	}
	for _, r := range res.Rejected {
		if want[r.Index] != r.Reason {
			t.Errorf("reading %d rejected as %q, want %q", r.Index, r.Reason, want[r.Index])
		}
	}
	if !res.ServerTime.Equal(now) {
		t.Errorf("server_time = %s", res.ServerTime)
	}

	// The same batch again: nothing new, nothing lost (a phone retrying after a lost answer).
	again := c.Upload(bind.Device.Id, batch...)
	if again.Accepted != 0 || again.Duplicates != 4 {
		t.Errorf("re-upload: accepted %d duplicates %d, want 0 and 4", again.Accepted, again.Duplicates)
	}
	if n := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id); n != 4 {
		t.Errorf("%d rows stored, want 4", n)
	}

	// Newest first; a soil-only reading has no temperature; an implausible battery value is dropped.
	var page apigen.ReadingPage
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/readings?limit=3", nil).OK(200).Into(&page)
	if len(page.Items) != 3 || page.NextCursor == nil || !page.Items[0].MeasuredAt.Equal(now.Add(3*time.Minute)) {
		t.Fatalf("first page = %+v", page)
	}
	soilOnly := page.Items[2]
	if soilOnly.TemperatureC != nil || *soilOnly.SoilMoisturePct != 33.3 || soilOnly.BatteryPct != nil || *soilOnly.LightLux != 120 {
		t.Errorf("soil-only reading = %+v", soilOnly)
	}
	var rest apigen.ReadingPage
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/readings?limit=3&cursor="+*page.NextCursor, nil).OK(200).Into(&rest)
	if len(rest.Items) != 1 || rest.NextCursor != nil {
		t.Errorf("second page = %+v", rest)
	}
	// Incremental fetch: only what is newer than what the app already has.
	var newer apigen.ReadingPage
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/readings?after="+now.Format(time.RFC3339), nil).OK(200).Into(&newer)
	if len(newer.Items) != 1 {
		t.Errorf("readings after now: %d, want 1", len(newer.Items))
	}
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/readings?cursor=garbage", nil).Fails(422, "invalid_request")

	// More than 500 readings in one call is a contract violation.
	big := make([]map[string]any, 501)
	for i := range big {
		big[i] = testkit.R(now.Add(-time.Duration(i)*time.Second), 20, 50, 40)
	}
	c.Do(http.MethodPost, "/devices/"+bind.Device.Id.String()+"/readings", map[string]any{"readings": big}).Fails(422, "invalid_request")
}

func TestDeviceUploadsWithItsOwnKey(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, dev := app.Owner()
	path := "/ingest/devices/" + dev.Device.Serial + "/readings"

	device := app.Client() // no user token: the device authenticates with its key
	body := func(at time.Time) map[string]any {
		return map[string]any{"readings": []any{testkit.R(at, 21, 48, 52)}, "device": map[string]any{"battery_pct": 70, "rssi_dbm": -85}}
	}

	device.Do(http.MethodPost, path, body(app.Clock.Now())).Fails(401, "device_key_invalid")
	device.Header.Set("X-Device-Key", "dk_wrong")
	device.Do(http.MethodPost, path, body(app.Clock.Now())).Fails(401, "device_key_invalid")
	// The claim code is not an upload key: a past owner who knows it cannot forge readings.
	device.Header.Set("X-Device-Key", dev.ClaimCode)
	device.Do(http.MethodPost, path, body(app.Clock.Now())).Fails(401, "device_key_invalid")
	device.Do(http.MethodPost, "/ingest/devices/PEMUNKNOWN00/readings", body(app.Clock.Now())).Fails(401, "device_key_invalid")

	device.Header.Set("X-Device-Key", dev.IngestKey)
	app.Clock.Advance(10 * time.Minute)
	var res apigen.ReadingsUploadResult
	device.Do(http.MethodPost, path, body(app.Clock.Now())).OK(200).Into(&res)
	if res.Accepted != 1 {
		t.Fatalf("device upload = %+v", res)
	}
	home := c.Home()
	if *home.LatestReading.SoilMoisturePct != 52 || *home.Device.BatteryPct != 70 || home.Device.Signal != "weak" {
		t.Errorf("home after device upload: reading=%+v device=%+v", home.LatestReading, home.Device)
	}
	if n := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1 AND source = 2`, bind.Plant.Id); n != 1 {
		t.Errorf("%d rows with source 'device', want 1", n)
	}
}

// PRD FR-2: "Offline" when no data has been received for more than two hours.
func TestOfflineAfterTwoHoursWithoutData(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()

	app.Clock.Advance(2 * time.Hour)
	c.Refresh()
	if home := c.Home(); !home.Device.Online || home.Mood.State != "ok" {
		t.Errorf("exactly two hours: device=%+v mood=%+v", home.Device, home.Mood)
	}
	app.Clock.Advance(time.Second)
	home := c.Home()
	if home.Device.Online || home.Mood.State != "offline" || home.Mood.Code != "peaceful" || home.Mood.Title == "" {
		t.Errorf("after two hours: device=%+v mood=%+v", home.Device, home.Mood)
	}
	// The last known values stay visible (PRD section 7: cached data with an offline indicator).
	if home.LatestReading == nil || len(home.Metrics) != 3 || home.Metrics[0].Value == nil {
		t.Errorf("offline home lost its data: %+v", home.Metrics)
	}

	// An upload without new readings does not bring the device back; new data does.
	c.Do(http.MethodPost, "/devices/"+bind.Device.Id.String()+"/readings", map[string]any{"readings": []any{}, "device": map[string]any{"battery_pct": 50}}).OK(200)
	if home := c.Home(); home.Device.Online || *home.Device.BatteryPct != 50 {
		t.Errorf("empty upload: device=%+v", home.Device)
	}
	c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 22, 50, 45))
	if home := c.Home(); !home.Device.Online || home.Mood.State != "ok" {
		t.Errorf("after new data: device=%+v mood=%+v", home.Device, home.Mood)
	}
}

func TestHistoryBucketsForAllThreeRanges(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	app.Backdate(bind.Device.Id, 30*24*time.Hour)

	// Thirty days of ten-minute readings, uploaded in batches of 500 as the app would.
	now := app.Clock.Now() // 2026-11-20 10:00:00 UTC
	var batch []map[string]any
	total := 0
	flush := func() {
		if len(batch) > 0 {
			total += int(c.Upload(bind.Device.Id, batch...).Accepted)
			batch = batch[:0]
		}
	}
	for at := now.Add(-30*24*time.Hour + 10*time.Minute); at.Before(now); at = at.Add(10 * time.Minute) {
		hour := float64(at.Hour())
		batch = append(batch, testkit.R(at, 18+hour/4, 50, 60-hour))
		if len(batch) == 500 {
			flush()
		}
	}
	flush()
	if want := 30*144 - 1; total != want { // the reading at "now" already exists from Owner()
		t.Fatalf("stored %d readings, want %d", total, want)
	}
	path := "/plants/" + bind.Plant.Id.String() + "/history"

	var day apigen.History
	c.Do(http.MethodGet, path+"?range=24h", nil).OK(200).Into(&day)
	if day.Unit != "10min" || len(day.Buckets) != 144 || day.To.Sub(day.From) != 24*time.Hour {
		t.Errorf("24h: unit %s, %d buckets, %s to %s", day.Unit, len(day.Buckets), day.From, day.To)
	}
	if day.Stats.Samples != 144 || *day.Stats.TemperatureMin != 18 || *day.Stats.TemperatureMax != 23.75 {
		t.Errorf("24h stats = %+v (min %v max %v)", day.Stats, *day.Stats.TemperatureMin, *day.Stats.TemperatureMax)
	}

	var week apigen.History
	c.Do(http.MethodGet, path+"?range=7d", nil).OK(200).Into(&week)
	if week.Unit != "hour" || len(week.Buckets) != 168 || week.Buckets[0].Samples != 6 {
		t.Errorf("7d: unit %s, %d buckets, first has %d samples", week.Unit, len(week.Buckets), week.Buckets[0].Samples)
	}

	var month apigen.History
	c.Do(http.MethodGet, path+"?range=30d", nil).OK(200).Into(&month)
	if month.Unit != "day" || len(month.Buckets) != 30 || month.Tz != "UTC" {
		t.Errorf("30d: unit %s, %d buckets, tz %s", month.Unit, len(month.Buckets), month.Tz)
	}
	full := month.Buckets[10]
	if full.Samples != 144 || *full.SoilMoistureMin != 37 || *full.SoilMoistureMax != 60 || *full.HumidityAvg != 50 {
		t.Errorf("a full day bucket = %+v", full)
	}

	c.Do(http.MethodGet, path, nil).Fails(422, "invalid_request")
	c.Do(http.MethodGet, path+"?range=1y", nil).Fails(422, "invalid_request")
	c.Do(http.MethodGet, path+"?range=7d&tz=Mars/Olympus", nil).Fails(422, "invalid_request")
	c.Do(http.MethodGet, "/plants/"+uuid.NewString()+"/history?range=24h", nil).Fails(404, "not_found")
}

// Day buckets follow the reader's local days: a half-hour zone, and a day with 25 hours.
func TestHistoryDaysFollowTheTimeZone(t *testing.T) {
	app := testkit.NewApp(t)
	// Tuesday after the end of European summer time (Sunday 2026-10-25 had 25 hours).
	app.Clock.Set(time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC))
	c := app.Client()
	c.SignIn("")
	dev := app.NewDevice()
	bind := c.Bind(dev)
	app.Backdate(bind.Device.Id, 5*24*time.Hour)

	now := app.Clock.Now()
	var batch []map[string]any
	for at := now.Add(-4 * 24 * time.Hour); !at.After(now); at = at.Add(10 * time.Minute) {
		batch = append(batch, testkit.R(at, 20, 50, 40))
		if len(batch) == 500 {
			c.Upload(bind.Device.Id, batch...)
			batch = batch[:0]
		}
	}
	c.Upload(bind.Device.Id, batch...)
	path := "/plants/" + bind.Plant.Id.String() + "/history?range=30d&tz="

	var berlin apigen.History
	c.Do(http.MethodGet, path+"Europe/Berlin", nil).OK(200).Into(&berlin)
	samples := map[string]int32{}
	for _, b := range berlin.Buckets {
		samples[b.Start.Format(time.RFC3339)] = b.Samples
	}
	// Local midnight on the 25th is 22:00 UTC the day before (still summer time); the day
	// lasts 25 hours, so it holds 150 ten-minute readings. The 26th is a normal winter day.
	if samples["2026-10-24T22:00:00Z"] != 150 || samples["2026-10-25T23:00:00Z"] != 144 {
		t.Errorf("Berlin day buckets: %v", samples)
	}

	var kolkata apigen.History
	c.Do(http.MethodGet, path+"Asia/Kolkata", nil).OK(200).Into(&kolkata)
	for _, b := range kolkata.Buckets {
		if b.Start.Minute() != 30 || b.Start.Hour() != 18 { // local midnight is 18:30 UTC
			t.Errorf("Kolkata day bucket starts at %s", b.Start)
		}
	}
	var hours apigen.History
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/history?range=7d&tz=Asia/Kolkata", nil).OK(200).Into(&hours)
	if len(hours.Buckets) == 0 || hours.Buckets[0].Start.Minute() != 30 || hours.To.Minute() != 30 {
		t.Errorf("Kolkata hour buckets start at %s, window ends %s", hours.Buckets[0].Start, hours.To)
	}

	// Without ?tz the account's time zone is used.
	c.Do(http.MethodPatch, "/me", map[string]any{"timezone": "Asia/Kolkata"}).OK(200)
	var own apigen.History
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/history?range=30d", nil).OK(200).Into(&own)
	if own.Tz != "Asia/Kolkata" || own.Buckets[0].Start.Minute() != 30 {
		t.Errorf("account time zone not used: tz %s, first bucket %s", own.Tz, own.Buckets[0].Start)
	}
}

// Readings are stored in monthly partitions. A month nobody prepared (a deploy without the
// sweep, a clock far ahead) must not lose data.
func TestMissingPartitionIsCreatedOnDemand(t *testing.T) {
	app := testkit.NewApp(t)
	app.Clock.Set(time.Date(2029, 3, 15, 8, 0, 0, 0, time.UTC))
	c := app.Client()
	c.SignIn("")
	dev := app.NewDevice()
	bind := c.Bind(dev)

	if n := app.Count(`SELECT count(*) FROM pg_tables WHERE tablename = 'telemetry_readings_2029_03'`); n != 0 {
		t.Skip("partition already exists; nothing to test")
	}
	res := c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 21, 50, 40))
	if res.Accepted != 1 {
		t.Fatalf("upload into a month without a partition: %+v", res)
	}
	if n := app.Count(`SELECT count(*) FROM pg_tables WHERE tablename = 'telemetry_readings_2029_03'`); n != 1 {
		t.Error("partition was not created")
	}
	if home := c.Home(); home.LatestReading == nil {
		t.Error("the reading is not visible")
	}
}

func TestEmojiStatusFollowsTheReadings(t *testing.T) {
	app := testkit.NewApp(t)
	// An unidentified plant, with plantie's generic profile: temperature 5/15/32/38 °C, air
	// by vapour pressure deficit 0.25/0.4/1.4/2.2 kPa (so the humidity that counts as dry
	// depends on the temperature), soil 15/30/60/80 %.
	c, bind, _ := app.Owner()

	cases := []struct {
		name               string
		temp, hum, soil    float64
		code, severity     string
		soilLevel, soilLbl string
	}{
		{"healthy", 23, 55, 45, "happy", "ok", "ideal", "Good"},
		{"dry soil", 23, 55, 22, "thirsty", "warning", "low", "Dry · water soon"},
		{"very dry soil", 23, 55, 8, "thirsty", "critical", "critical_low", "Very dry · water now"},
		{"overwatered", 23, 55, 92, "drowned", "critical", "critical_high", "Waterlogged"},
		{"heat", 40, 85, 45, "hot", "critical", "ideal", "Good"},
		{"cool", 14, 55, 45, "cold", "warning", "ideal", "Good"},
		{"frost", 4, 55, 45, "frozen", "critical", "ideal", "Good"},
		{"dry air", 23, 30, 45, "dry", "warning", "ideal", "Good"},
		{"humid air", 23, 95, 45, "stuffy", "critical", "ideal", "Good"},
		// Several problems: the critical one wins over a warning.
		{"cool and waterlogged", 14, 55, 92, "drowned", "critical", "critical_high", "Waterlogged"},
		// Same severity: temperature before soil before air.
		{"cool, dry soil, dry air", 14, 10, 22, "cold", "warning", "low", "Dry · water soon"},
		// The same 30 % humidity that is dry at 23 °C is comfortable in a cool room.
		{"30 % in a cool room", 16, 30, 45, "happy", "ok", "ideal", "Good"},
	}
	for _, tc := range cases {
		app.Clock.Advance(10 * time.Minute)
		c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), tc.temp, tc.hum, tc.soil))
		home := c.Home()
		if home.Mood.Code != tc.code || home.Mood.Severity != tc.severity || home.Mood.Emoji == "" {
			t.Errorf("%s: mood = %+v, want %s/%s", tc.name, home.Mood, tc.code, tc.severity)
		}
		for _, m := range home.Metrics {
			if m.Key == "soil_moisture" && (m.Level != tc.soilLevel || m.Label != tc.soilLbl) {
				t.Errorf("%s: soil gauge = %s %q, want %s %q", tc.name, m.Level, m.Label, tc.soilLevel, tc.soilLbl)
			}
		}
	}

	// A healthy plant dozes in the late evening and sleeps at night, by the account's clock.
	c.Do(http.MethodPatch, "/me", map[string]any{"timezone": "Asia/Tokyo"}).OK(200) // UTC+9
	app.Clock.Set(time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC))                   // 23:00 in Tokyo
	c.Refresh()
	c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 23, 55, 45))
	if home := c.Home(); home.Mood.Code != "doze_off" {
		t.Errorf("23:00 local: mood = %+v", home.Mood)
	}
	app.Clock.Advance(3 * time.Hour) // 02:00 in Tokyo
	c.Refresh()
	c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 23, 55, 45))
	if home := c.Home(); home.Mood.Code != "hibernation" {
		t.Errorf("02:00 local: mood = %+v", home.Mood)
	}

	// Labels and the status title follow the request language.
	c.Lang = "zh"
	home := c.Home()
	if home.Mood.Title != "睡着了" || home.Metrics[0].Name != "温度" || home.Metrics[0].Label != "适宜" {
		t.Errorf("Chinese home: title %q, metric %q %q", home.Mood.Title, home.Metrics[0].Name, home.Metrics[0].Label)
	}
}

// The app and the device itself may upload the same buffered samples at the same moment,
// each in whatever order it kept them. Every sample is stored exactly once and neither
// uploader gets an error (the batches are inserted in time order, so the two transactions
// cannot deadlock on each other's rows).
func TestBothPathsUploadTheSameSamplesAtOnce(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, dev := app.Owner()
	app.Clock.Advance(10 * time.Minute)
	now := app.Clock.Now()

	const n = 300
	newestFirst, oldestFirst := make([]any, n), make([]any, n)
	for i := 0; i < n; i++ {
		r := testkit.R(now.Add(-time.Duration(i)*time.Second), 21, 50, 40)
		newestFirst[i], oldestFirst[n-1-i] = r, r
	}
	device := app.Client()
	device.Header.Set("X-Device-Key", dev.IngestKey)
	before := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id)

	results := testkit.Parallel(8, func(i int) *testkit.Response {
		var res *testkit.Response
		var err error
		if i%2 == 0 {
			res, err = c.Try(http.MethodPost, "/devices/"+bind.Device.Id.String()+"/readings", map[string]any{"readings": newestFirst})
		} else {
			res, err = device.Try(http.MethodPost, "/ingest/devices/"+dev.Device.Serial+"/readings", map[string]any{"readings": oldestFirst})
		}
		if err != nil {
			t.Error(err)
		}
		return res
	})
	accepted := 0
	for i, res := range results {
		if res == nil {
			continue
		}
		var out apigen.ReadingsUploadResult
		res.OK(200).Into(&out)
		if int(out.Accepted)+int(out.Duplicates) != n || len(out.Rejected) != 0 {
			t.Errorf("upload %d: %+v", i, out)
		}
		accepted += int(out.Accepted)
	}
	if stored := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id) - before; accepted != n || stored != n {
		t.Errorf("accepted %d and stored %d of %d samples", accepted, stored, n)
	}
}

// What a device says about itself never costs a reading: the "unknown" values firmware and
// Bluetooth stacks really send (battery 255, signal 127) are ignored, not refused.
func TestImplausibleDeviceReportIsIgnoredNotRefused(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	path := "/devices/" + bind.Device.Id.String()
	app.Clock.Advance(time.Minute)

	var res apigen.ReadingsUploadResult
	c.Do(http.MethodPost, path+"/readings", map[string]any{
		"readings": []any{map[string]any{"measured_at": app.Clock.Now().Format(time.RFC3339), "soil_moisture_pct": 41, "battery_pct": 255}},
		"device":   map[string]any{"battery_pct": 255, "rssi_dbm": 127, "report_interval_min": 0, "firmware_version": ""},
	}).OK(200).Into(&res)
	if res.Accepted != 1 || len(res.Rejected) != 0 {
		t.Fatalf("upload = %+v", res)
	}
	var before apigen.Device
	c.Do(http.MethodGet, path, nil).OK(200).Into(&before)

	// A plausible report is taken; a later implausible one leaves it as it was.
	app.Clock.Advance(time.Minute)
	c.Do(http.MethodPost, path+"/readings", map[string]any{
		"readings": []any{}, "device": map[string]any{"battery_pct": 64, "rssi_dbm": -70, "report_interval_min": 30, "firmware_version": "2.2.0"},
	}).OK(200)
	c.Do(http.MethodPost, path+"/readings", map[string]any{
		"readings": []any{}, "device": map[string]any{"battery_pct": -1, "rssi_dbm": 0x7fff, "report_interval_min": 100000},
	}).OK(200)
	var after apigen.Device
	c.Do(http.MethodGet, path, nil).OK(200).Into(&after)
	if after.BatteryPct == nil || *after.BatteryPct != 64 || after.RssiDbm == nil || *after.RssiDbm != -70 || after.Signal != "medium" ||
		after.ReportedIntervalMin == nil || *after.ReportedIntervalMin != 30 || after.FirmwareVersion == nil || *after.FirmwareVersion != "2.2.0" {
		t.Errorf("device after the reports = battery %v rssi %v signal %s interval %v firmware %v",
			deref(after.BatteryPct), deref(after.RssiDbm), after.Signal, deref(after.ReportedIntervalMin), deref(after.FirmwareVersion))
	}
	if before.RssiDbm != nil && *before.RssiDbm == 127 {
		t.Errorf("an unavailable signal reading was stored: %d", *before.RssiDbm)
	}
	if before.BatteryPct != nil && *before.BatteryPct == 255 {
		t.Errorf("an unknown battery level was stored: %d", *before.BatteryPct)
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// Firmware often writes null for a sensor it did not read. In the two upload schemas null
// means the same as leaving the field out; a reading with nothing measured is still judged
// on its own.
func TestNullMeansNotMeasured(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	app.Clock.Advance(2 * time.Minute)
	at := func(secondsAgo int) string {
		return app.Clock.Now().Add(-time.Duration(secondsAgo) * time.Second).Format(time.RFC3339)
	}

	var res apigen.ReadingsUploadResult
	c.Do(http.MethodPost, "/devices/"+bind.Device.Id.String()+"/readings", `{
		"readings": [
			{"measured_at": "`+at(20)+`", "temperature_c": 21.5, "humidity_pct": null, "soil_moisture_pct": null, "light_lux": null, "battery_pct": null},
			{"measured_at": "`+at(10)+`", "temperature_c": null, "humidity_pct": null, "soil_moisture_pct": null}
		],
		"device": {"battery_pct": null, "rssi_dbm": null, "firmware_version": null, "report_interval_min": null}
	}`).OK(200).Into(&res)
	if res.Accepted != 1 || len(res.Rejected) != 1 || res.Rejected[0].Index != 1 || res.Rejected[0].Reason != "empty" {
		t.Fatalf("upload = %+v", res)
	}

	var page apigen.ReadingPage
	c.Do(http.MethodGet, "/plants/"+bind.Plant.Id.String()+"/readings?limit=1", nil).OK(200).Into(&page)
	if r := page.Items[0]; r.TemperatureC == nil || *r.TemperatureC != 21.5 || r.HumidityPct != nil || r.SoilMoisturePct != nil {
		t.Errorf("stored reading = %+v", r)
	}
	// What the API sends back still never contains null (the contract check on every
	// response would have failed above otherwise).
}
