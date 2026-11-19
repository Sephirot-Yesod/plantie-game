package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

func diagnose(c *testkit.Client, plantID uuid.UUID, key string) *testkit.Response {
	if key == "" {
		key = uuid.NewString()
	}
	c.Header.Set("Idempotency-Key", key)
	defer c.Header.Del("Idempotency-Key")
	return c.Do(http.MethodPost, "/diagnoses", map[string]any{"plant_id": plantID})
}

func quotaOf(c *testkit.Client) apigen.DiagnosisQuota {
	var q apigen.DiagnosisQuota
	c.Do(http.MethodGet, "/diagnosis-quota", nil).OK(200).Into(&q)
	return q
}

// weekOfReadings uploads seven days of hourly readings ending now: comfortable temperature
// and air, soil drying slowly from 58% (watered a week ago).
func weekOfReadings(app *testkit.App, c *testkit.Client, bind apigen.BindResult) {
	app.Backdate(bind.Device.Id, 8*24*time.Hour)
	now := app.Clock.Now()
	var batch []map[string]any
	for i := 7 * 24; i >= 1; i-- {
		at := now.Add(-time.Duration(i) * time.Hour)
		soil := 58 - float64(7*24-i)*0.1 // 58% falling to about 41%
		batch = append(batch, testkit.R(at, 22+float64(at.Hour()%6)/2, 55, soil))
	}
	c.Upload(bind.Device.Id, batch...)
}

// PRD acceptance 2: a free user's sixth diagnosis is blocked; membership unlocks at once.
func TestSixthDiagnosisIsBlockedUntilVIP(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	weekOfReadings(app, c, bind)

	var first apigen.Diagnosis
	for i := 0; i < 5; i++ {
		var d apigen.Diagnosis
		diagnose(c, bind.Plant.Id, "").OK(200).Into(&d)
		if !d.Charged || !d.Expert.Locked || len(d.Expert.Sections) != 0 {
			t.Fatalf("free diagnosis %d: charged=%v expert=%+v", i+1, d.Charged, d.Expert)
		}
		if i == 0 {
			first = d
		}
		if q := quotaOf(c); q.Used != int32(i+1) || q.Remaining != int32(4-i) || q.Unlimited {
			t.Fatalf("after %d diagnoses: quota %+v", i+1, q)
		}
	}

	env := diagnose(c, bind.Plant.Id, "").Fails(402, "diagnosis_quota_exhausted")
	if testkit.Param(env, "limit") != float64(5) || testkit.Param(env, "resets_at") != "2026-12-01T00:00:00Z" {
		t.Errorf("quota error params = %v", env.Params)
	}
	if !strings.Contains(env.Detail, "5") {
		t.Errorf("detail = %q", env.Detail)
	}
	if n := app.Count(`SELECT count(*) FROM diagnoses WHERE user_id = $1`, c.UserID); n != 5 {
		t.Errorf("%d reports stored, want 5 (a blocked request must leave nothing behind)", n)
	}
	if app.Count(`SELECT count(*) FROM events WHERE name = 'diagnosis_blocked_quota'`) != 1 {
		t.Error("blocked diagnosis not recorded")
	}
	// Reading old reports stays free.
	c.Do(http.MethodGet, "/diagnoses/"+first.Id.String(), nil).OK(200)
	if q := quotaOf(c); q.Used != 5 {
		t.Errorf("reading a report changed the allowance: %+v", q)
	}

	// Membership (here: a grant standing in for the purchase) applies to the very next call.
	app.GrantVIP(c.UserID, 30)
	if q := quotaOf(c); !q.Unlimited {
		t.Errorf("VIP quota = %+v", q)
	}
	var vip apigen.Diagnosis
	diagnose(c, bind.Plant.Id, "").OK(200).Into(&vip)
	if vip.Charged || vip.Expert.Locked || len(vip.Expert.Sections) != 3 {
		t.Fatalf("VIP diagnosis: charged=%v expert=%+v", vip.Charged, vip.Expert)
	}
	if vip.Expert.Sections[0].Key != "risk" || len(vip.Expert.Sections[0].Items) == 0 || vip.Expert.Sections[2].Title != "Fertiliser schedule" {
		t.Errorf("expert sections = %+v", vip.Expert.Sections)
	}
	// Reports made before subscribing unlock too.
	var unlocked apigen.Diagnosis
	c.Do(http.MethodGet, "/diagnoses/"+first.Id.String(), nil).OK(200).Into(&unlocked)
	if unlocked.Expert.Locked || len(unlocked.Expert.Sections) != 3 {
		t.Errorf("an earlier report stayed locked: %+v", unlocked.Expert)
	}
	if me := c.Me(); !me.Membership.IsVip || me.Membership.Tier != "vip" || me.Membership.VipUntil == nil || me.Membership.Sources[0] != "dev" {
		t.Errorf("membership = %+v", me.Membership)
	}

	// When the membership ends the allowance is where it was: VIP diagnoses were not counted.
	app.Clock.Advance(31 * 24 * time.Hour) // also a new month: 2026-12-21
	c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 22, 55, 45))
	if q := quotaOf(c); q.Unlimited || q.Used != 0 || q.Remaining != 5 || q.Period != "2026-12" {
		t.Errorf("after VIP ended, in a new month: %+v", q)
	}
	var again apigen.Diagnosis
	diagnose(c, bind.Plant.Id, "").OK(200).Into(&again)
	if !again.Charged || !again.Expert.Locked {
		t.Errorf("free again: charged=%v locked=%v", again.Charged, again.Expert.Locked)
	}
}

func TestDiagnosisAllowanceUnderParallelRequests(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	for i := 0; i < 4; i++ {
		diagnose(c, bind.Plant.Id, "").OK(200)
	}

	// Ten taps at once with one diagnosis left: exactly one report, nine refusals.
	results := testkit.Parallel(10, func(int) *testkit.Response {
		clone := *c
		clone.Header = http.Header{"Idempotency-Key": []string{uuid.NewString()}}
		res, _ := clone.Try(http.MethodPost, "/diagnoses", map[string]any{"plant_id": bind.Plant.Id})
		return res
	})
	ok, blocked := 0, 0
	for _, r := range results {
		switch {
		case r != nil && r.Status == 200:
			ok++
		case r != nil && r.Code() == "diagnosis_quota_exhausted":
			blocked++
		}
	}
	if ok != 1 || blocked != 9 {
		t.Fatalf("10 parallel requests at 4 used: %d succeeded, %d blocked", ok, blocked)
	}
	if q := quotaOf(c); q.Used != 5 || q.Remaining != 0 {
		t.Errorf("quota = %+v", q)
	}
	if n := app.Count(`SELECT count(*) FROM diagnoses WHERE user_id = $1`, c.UserID); n != 5 {
		t.Errorf("%d reports stored, want 5", n)
	}
}

// A retried request (lost answer, double tap) must not produce or charge a second report.
func TestDiagnosisIdempotencyKey(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	key := uuid.NewString()

	var a, b apigen.Diagnosis
	diagnose(c, bind.Plant.Id, key).OK(200).Into(&a)
	diagnose(c, bind.Plant.Id, key).OK(200).Into(&b)
	if a.Id != b.Id {
		t.Errorf("same key gave two reports: %s and %s", a.Id, b.Id)
	}
	if q := quotaOf(c); q.Used != 1 {
		t.Errorf("allowance used %d times for one key", q.Used)
	}

	// The same key sent several times at once.
	key2 := uuid.NewString()
	results := testkit.Parallel(6, func(int) *testkit.Response {
		clone := *c
		clone.Header = http.Header{"Idempotency-Key": []string{key2}}
		res, _ := clone.Try(http.MethodPost, "/diagnoses", map[string]any{"plant_id": bind.Plant.Id})
		return res
	})
	ids := map[string]bool{}
	for _, r := range results {
		if r == nil || r.Status != 200 {
			t.Fatalf("parallel same-key request failed: %+v", r)
		}
		var d apigen.Diagnosis
		r.Into(&d)
		ids[d.Id.String()] = true
	}
	if len(ids) != 1 {
		t.Errorf("one key produced %d reports", len(ids))
	}
	if q := quotaOf(c); q.Used != 2 {
		t.Errorf("allowance used %d, want 2", q.Used)
	}

	// The header is part of the contract.
	c.Do(http.MethodPost, "/diagnoses", map[string]any{"plant_id": bind.Plant.Id}).Fails(422, "invalid_request")
}

func TestDiagnosisNeedsAnOnlineDevice(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")
	dev := app.NewDevice()
	bind := c.Bind(dev)

	// Bound but never reported.
	diagnose(c, bind.Plant.Id, "").Fails(409, "device_offline")

	c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 23, 55, 45))
	var d apigen.Diagnosis
	diagnose(c, bind.Plant.Id, "").OK(200).Into(&d)
	// PRD: the first diagnosis works right after binding; one reading is thin evidence.
	if d.Confidence != "low" || d.ConfidenceNote == nil || d.Score < 85 || d.Verdict != "healthy" {
		t.Errorf("first diagnosis = score %d verdict %s confidence %s note %v", d.Score, d.Verdict, d.Confidence, d.ConfidenceNote)
	}

	// PRD FR-4: not while the device is offline; no allowance is used for the attempt.
	app.Clock.Advance(2*time.Hour + time.Minute)
	diagnose(c, bind.Plant.Id, "").Fails(409, "device_offline")
	if q := quotaOf(c); q.Used != 1 {
		t.Errorf("a refused diagnosis used the allowance: %+v", q)
	}

	diagnose(c, uuid.New(), "").Fails(404, "not_found")
	_, otherBind, _ := app.Owner()
	diagnose(c, otherBind.Plant.Id, "").Fails(404, "not_found")
}

func TestDiagnosisReportContent(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	weekOfReadings(app, c, bind)
	c.Do(http.MethodPatch, "/plants/"+bind.Plant.Id.String(), map[string]any{"name": "Monty", "species_key": "monstera_deliciosa"}).OK(200)
	app.GrantVIP(c.UserID, 30)

	var d apigen.Diagnosis
	diagnose(c, bind.Plant.Id, "").OK(200).Into(&d)

	if d.PlantName != "Monty" || d.SpeciesKey != "monstera_deliciosa" || d.SpeciesName != "Swiss Cheese Plant" || d.Confidence != "normal" {
		t.Errorf("header = %+v", d)
	}
	if d.Score < 70 || d.Score > 100 || (d.Verdict != "healthy" && d.Verdict != "fair") || !strings.Contains(d.Summary, "Monty") {
		t.Errorf("score %d verdict %s summary %q", d.Score, d.Verdict, d.Summary)
	}
	// Four dimensions as in the prototype; light is honest about having no sensor.
	if len(d.Dimensions) != 4 {
		t.Fatalf("dimensions = %+v", d.Dimensions)
	}
	byKey := map[string]apigen.DiagnosisDimension{}
	for _, dim := range d.Dimensions {
		byKey[dim.Key] = dim
	}
	if dim := byKey["temperature"]; dim.Status != "ideal" || dim.Name != "Temperature" || !strings.Contains(dim.Text, "°C") || *dim.Unit != "celsius" {
		t.Errorf("temperature = %+v", dim)
	}
	if dim := byKey["soil_moisture"]; dim.Status != "ideal" || !strings.Contains(dim.Text, "days") {
		t.Errorf("soil (should carry the dry-down forecast) = %+v", dim)
	}
	if dim := byKey["light"]; dim.Status != "not_measured" || dim.StatusText != "Not measured" || dim.Value != nil {
		t.Errorf("light = %+v", dim)
	}
	if len(d.Tips) == 0 || len(d.Tips) > 3 {
		t.Errorf("tips = %v", d.Tips)
	}
	// Seven-day plan starting on the day of the report, every day with something to show.
	if len(d.CarePlan) != 7 || d.CarePlan[0].Day != 1 || d.CarePlan[0].Date.Format("2006-01-02") != "2026-11-20" || d.CarePlan[6].Date.Format("2006-01-02") != "2026-11-26" {
		t.Fatalf("care plan = %+v", d.CarePlan)
	}
	for _, day := range d.CarePlan {
		if len(day.Tasks) == 0 {
			t.Errorf("day %d has no entry", day.Day)
		}
	}
	if last := d.CarePlan[6].Tasks; last[len(last)-1] != "Run a new diagnosis" {
		t.Errorf("day 7 = %v", last)
	}
	if risk := d.Expert.Sections[0]; !strings.Contains(risk.Items[0], "Swiss Cheese Plant") || !strings.Contains(risk.Items[0], "21°C–29°C") {
		t.Errorf("expert risk = %v", risk.Items)
	}

	// The same stored report in French and in Fahrenheit.
	c.Do(http.MethodPatch, "/me", map[string]any{"temperature_unit": "fahrenheit"}).OK(200)
	c.Lang = "fr"
	var fr apigen.Diagnosis
	c.Do(http.MethodGet, "/diagnoses/"+d.Id.String(), nil).OK(200).Into(&fr)
	if fr.Id != d.Id || fr.Score != d.Score || fr.VerdictText == d.VerdictText || fr.SpeciesName != "Monstera" {
		t.Errorf("French report: verdict %q", fr.VerdictText)
	}
	for _, dim := range fr.Dimensions {
		if dim.Key == "temperature" && (dim.Name != "Température" || !strings.Contains(dim.Text, "°F") || strings.Contains(dim.Text, "°C")) {
			t.Errorf("French temperature = %+v", dim)
		}
	}
	if fr.Expert.Sections[1].Title != "Plan de transition saisonnière" || !strings.Contains(fr.Expert.Sections[0].Items[0], "70°F–84°F") {
		t.Errorf("French expert = %+v", fr.Expert.Sections)
	}
	if strings.Contains(strings.Join(fr.Tips, " "), "srv.") || strings.Contains(fr.Summary, "{") {
		t.Errorf("unrendered text in the French report: %v / %q", fr.Tips, fr.Summary)
	}
}

func TestDiagnosisReactsToProblems(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	app.Backdate(bind.Device.Id, 3*24*time.Hour)
	now := app.Clock.Now()
	// Two days near freezing with bone-dry soil. (The air is not a problem: at 2 °C even
	// 20 % humidity is a small vapour pressure deficit.)
	var batch []map[string]any
	for i := 48; i >= 1; i-- {
		batch = append(batch, testkit.R(now.Add(-time.Duration(i)*time.Hour), 2, 20, 6))
	}
	c.Upload(bind.Device.Id, batch...)
	app.Clock.Advance(10 * time.Minute)
	c.Upload(bind.Device.Id, testkit.R(app.Clock.Now(), 2, 20, 6))
	app.GrantVIP(c.UserID, 30)

	var d apigen.Diagnosis
	diagnose(c, bind.Plant.Id, "").OK(200).Into(&d)
	if d.Score > 40 || d.Verdict != "at_risk" {
		t.Errorf("score %d verdict %s for a freezing, dry plant", d.Score, d.Verdict)
	}
	tips := strings.Join(d.Tips, " | ")
	if !strings.Contains(tips, "Water thoroughly") || !strings.Contains(tips, "warmer") {
		t.Errorf("tips = %s", tips)
	}
	if day1 := strings.Join(d.CarePlan[0].Tasks, " | "); !strings.Contains(day1, "Water the plant") || !strings.Contains(day1, "warmer") {
		t.Errorf("day 1 = %s", day1)
	}
	risks := strings.Join(d.Expert.Sections[0].Items, " | ")
	if !strings.Contains(risks, "drought stress") || !strings.Contains(risks, "cold damage") {
		t.Errorf("expert risks = %s", risks)
	}
	if fert := d.Expert.Sections[2].Items[0]; !strings.Contains(fert, "pause feeding") {
		t.Errorf("fertiliser advice = %s", fert)
	}
}

func TestDiagnosisListAndUnbind(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, _ := app.Owner()
	app.GrantVIP(c.UserID, 30)
	for i := 0; i < 3; i++ {
		diagnose(c, bind.Plant.Id, "").OK(200)
		app.Clock.Advance(time.Minute)
	}

	var page apigen.DiagnosisPage
	c.Do(http.MethodGet, "/diagnoses?limit=2", nil).OK(200).Into(&page)
	if len(page.Items) != 2 || page.NextCursor == nil || !page.Items[0].CreatedAt.After(page.Items[1].CreatedAt) {
		t.Fatalf("first page = %+v", page)
	}
	if page.Items[0].VerdictText == "" || page.Items[0].Summary == "" {
		t.Errorf("summary item = %+v", page.Items[0])
	}
	var rest apigen.DiagnosisPage
	c.Do(http.MethodGet, "/diagnoses?limit=2&cursor="+*page.NextCursor, nil).OK(200).Into(&rest)
	if len(rest.Items) != 1 || rest.NextCursor != nil {
		t.Errorf("second page = %+v", rest)
	}
	if home := c.Home(); home.LatestDiagnosis == nil || home.LatestDiagnosis.Id != page.Items[0].Id {
		t.Errorf("home.latest_diagnosis = %+v", home.LatestDiagnosis)
	}

	// Unbinding hides the reports with the plant, but not the month's allowance count.
	c.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)
	var after apigen.DiagnosisPage
	c.Do(http.MethodGet, "/diagnoses", nil).OK(200).Into(&after)
	if len(after.Items) != 0 {
		t.Errorf("%d reports visible after unbinding", len(after.Items))
	}
	c.Do(http.MethodGet, "/diagnoses/"+page.Items[0].Id.String(), nil).Fails(404, "not_found")
}

func TestUnbindDoesNotResetTheAllowance(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, dev := app.Owner()
	for i := 0; i < 5; i++ {
		diagnose(c, bind.Plant.Id, "").OK(200)
	}
	c.Do(http.MethodDelete, "/devices/"+bind.Device.Id.String(), nil).OK(204)
	again := c.Bind(dev)
	c.Upload(again.Device.Id, testkit.R(app.Clock.Now().Add(time.Second), 23, 55, 45))
	diagnose(c, again.Plant.Id, "").Fails(402, "diagnosis_quota_exhausted")
}
