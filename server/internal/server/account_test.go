package server_test

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

func TestProfileUpdate(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")

	var me apigen.Me
	c.Do(http.MethodPatch, "/me", map[string]any{
		"nickname": "  Plant Lover ", "language": "zh-CN", "temperature_unit": "fahrenheit", "timezone": "America/New_York",
	}).OK(200).Into(&me)
	u := me.User
	if *u.Nickname != "Plant Lover" || u.Language != "zh" || u.TemperatureUnit != "fahrenheit" || u.Timezone != "America/New_York" {
		t.Errorf("updated user = %+v", u)
	}
	// The diagnosis month follows the account's time zone: 10:00 UTC is 05:00 in New York.
	if me.DiagnosisQuota.ResetsAt.Format(time.RFC3339) != "2026-12-01T05:00:00Z" {
		t.Errorf("quota resets at %s", me.DiagnosisQuota.ResetsAt)
	}

	// Only the fields sent change; an empty nickname clears it.
	var cleared apigen.Me
	c.Do(http.MethodPatch, "/me", map[string]any{"nickname": ""}).OK(200).Into(&cleared)
	if cleared.User.Nickname != nil || cleared.User.Language != "zh" || cleared.User.Timezone != "America/New_York" {
		t.Errorf("after clearing the nickname: %+v", cleared.User)
	}

	env := c.Do(http.MethodPatch, "/me", map[string]any{"language": "ja", "timezone": "Mars/Olympus"}).Fails(422, "invalid_request")
	if fields, _ := testkit.Param(env, "fields").([]any); len(fields) != 2 {
		t.Errorf("fields = %v", fields)
	}
	c.Do(http.MethodPatch, "/me", map[string]any{"temperature_unit": "kelvin"}).Fails(422, "invalid_request")
	c.Do(http.MethodPatch, "/me", map[string]any{"nickname": strings.Repeat("x", 31)}).Fails(422, "invalid_request")
}

// PRD FR-12 and acceptance 7: deletion with a seven-day window to change one's mind.
func TestAccountDeletionWithWithdrawalWindow(t *testing.T) {
	app := testkit.NewApp(t)
	c, bind, dev := app.Owner()
	email := c.Email
	app.Clock.Advance(61 * time.Second) // a new code needs the resend interval to pass
	other := app.Client()
	other.SignIn(email) // a second signed-in device of the same account

	var status apigen.DeletionStatus
	c.Do(http.MethodPost, "/me/deletion", nil).OK(200).Into(&status)
	if status.PurgeAfter.Sub(status.RequestedAt) != 7*24*time.Hour {
		t.Errorf("deletion status = %+v", status)
	}

	// Immediately: every session is over and the device is free for someone else.
	c.NoAutoRefresh = true
	c.Do(http.MethodGet, "/me", nil).Fails(401, "session_revoked")
	other.Do(http.MethodGet, "/home", nil).Fails(401, "session_revoked")
	c.Do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": c.RefreshToken}).Fails(401, "session_revoked")
	if n := app.Count(`SELECT count(*) FROM device_bindings WHERE device_id = $1 AND unbound_at IS NULL`, dev.Device.ID); n != 0 {
		t.Error("device still bound after the deletion request")
	}
	if n := app.Count(`SELECT count(*) FROM installations WHERE user_id = $1`, c.UserID); n != 0 {
		t.Error("installs still linked: push would still reach this account")
	}

	// The owner can sign in again during the window, but only to look and to withdraw.
	app.Clock.Advance(2 * time.Minute)
	back := app.Client()
	if back.SignIn(email) {
		t.Fatal("signing in during the window must find the same account")
	}
	me := back.Me()
	if me.User.Status != "pending_deletion" || me.User.Deletion == nil || !me.User.Deletion.PurgeAfter.Equal(status.PurgeAfter) {
		t.Errorf("account during the window = %+v", me.User)
	}
	back.Do(http.MethodGet, "/home", nil).Fails(403, "account_pending_deletion")
	back.Do(http.MethodGet, "/points", nil).Fails(403, "account_pending_deletion")
	back.TryBind(dev.Device.Serial, dev.ClaimCode).Fails(403, "account_pending_deletion")
	// The launch-time install registration is not part of what is blocked.
	back.Do(http.MethodPut, "/installations/"+back.InstallationID, map[string]any{"platform": "ios", "app_version": "1.0.0"}).OK(200)

	// Withdraw: active again, points intact; the device has to be bound again and brings
	// its plant back.
	var restored apigen.Me
	back.Do(http.MethodDelete, "/me/deletion", nil).OK(200).Into(&restored)
	if restored.User.Status != "active" || restored.User.Deletion != nil || restored.PointsBalance != 100 {
		t.Errorf("after withdrawal = %+v", restored)
	}
	back.Do(http.MethodDelete, "/me/deletion", nil).Fails(409, "deletion_not_pending")
	if again := back.Bind(dev); again.Plant.Id != bind.Plant.Id {
		t.Error("the plant did not come back after withdrawing")
	}

	// Second request, this time left alone. Nothing is erased before the window ends.
	back.Do(http.MethodPost, "/me/deletion", nil).OK(200)
	app.Clock.Advance(7*24*time.Hour - time.Minute)
	app.Sweep(server.SweepPurgeAccounts)
	if app.Count(`SELECT count(*) FROM users WHERE id = $1 AND status = 'pending_deletion'`, c.UserID) != 1 {
		t.Fatal("account erased before the window ended")
	}
	app.Clock.Advance(2 * time.Minute)
	if summary := app.Sweep(server.SweepPurgeAccounts); summary != "accounts=1" {
		t.Errorf("purge sweep: %s", summary)
	}

	// Erased: no personal data, no plant data, no points; only an anonymous tombstone.
	if app.Count(`SELECT count(*) FROM users WHERE id = $1 AND status = 'deleted' AND email IS NULL AND nickname IS NULL`, c.UserID) != 1 {
		t.Error("the user row was not anonymised")
	}
	for _, table := range []string{"sessions", "plants", "device_bindings", "diagnoses", "diagnosis_usage", "points_accounts", "points_lots", "points_ledger", "entitlements"} {
		if n := app.Count(`SELECT count(*) FROM `+table+` WHERE user_id = $1`, c.UserID); n != 0 {
			t.Errorf("%s: %d rows left for the erased account", table, n)
		}
	}
	if n := app.Count(`SELECT count(*) FROM telemetry_readings WHERE plant_id = $1`, bind.Plant.Id); n != 0 {
		t.Errorf("%d readings left", n)
	}
	if n := app.Count(`SELECT count(*) FROM events WHERE user_id = $1`, c.UserID); n != 0 {
		t.Errorf("%d events still point at the erased account", n)
	}
	if n := app.Count(`SELECT count(*) FROM auth_otps WHERE identifier = $1`, "email:"+email); n != 0 {
		t.Error("sign-in code row left behind")
	}

	// The address is free again: signing in creates a brand-new account ...
	fresh := app.Client()
	if !fresh.SignIn(email) || fresh.UserID == c.UserID {
		t.Error("the erased address did not start a new account")
	}
	// ... which cannot farm the bind bonus with the same monitor.
	if res := fresh.Bind(dev); res.PointsAwarded != 0 || res.Plant.Id == bind.Plant.Id {
		t.Errorf("re-registered account: %+v", res)
	}
}

// Every table that points at a user must be covered by the purge, or be listed as
// deliberately kept. This fails when someone adds a table and forgets deletion.
func TestEveryUserTableIsCoveredByThePurge(t *testing.T) {
	app := testkit.NewApp(t)

	rows, err := app.DB.Pool.Query(t.Context(), `
		SELECT c.table_name
		FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = 'public' AND c.column_name = 'user_id' AND t.table_type = 'BASE TABLE'
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if len(tables) < 10 {
		t.Fatalf("found only %d tables with user_id: %v", len(tables), tables)
	}

	covered := slices.Clone(server.RetainedUserTables)
	for _, p := range app.Server.Account.Purgers() {
		covered = append(covered, p.Tables...)
	}
	for _, table := range tables {
		if !slices.Contains(covered, table) {
			t.Errorf("table %q has a user_id column but no purger handles it (see internal/server/purge.go)", table)
		}
	}
	for _, table := range covered {
		if !slices.Contains(tables, table) {
			t.Errorf("purge list names %q, which has no user_id column (stale entry?)", table)
		}
	}
}

// jpegWithOrientation builds a JPEG of the given size (left half red, right half blue)
// carrying an EXIF orientation tag, the way phone cameras store photos.
func jpegWithOrientation(t *testing.T, w, h, orientation int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.Set(x, y, color.RGBA{R: 220, A: 255})
			} else {
				img.Set(x, y, color.RGBA{B: 220, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()

	// APP1 segment: "Exif\0\0", a little-endian TIFF header and one IFD entry (orientation).
	tiff := []byte("II*\x00\x08\x00\x00\x00")
	tiff = binary.LittleEndian.AppendUint16(tiff, 1)      // one entry
	tiff = binary.LittleEndian.AppendUint16(tiff, 0x0112) // Orientation
	tiff = binary.LittleEndian.AppendUint16(tiff, 3)      // SHORT
	tiff = binary.LittleEndian.AppendUint32(tiff, 1)
	tiff = binary.LittleEndian.AppendUint16(tiff, uint16(orientation))
	tiff = append(tiff, 0, 0, 0, 0, 0, 0) // value padding and "no next IFD"
	payload := append([]byte("Exif\x00\x00"), tiff...)
	segment := []byte{0xFF, 0xE1}
	segment = binary.BigEndian.AppendUint16(segment, uint16(len(payload)+2))
	segment = append(segment, payload...)

	out := append([]byte{}, raw[:2]...) // SOI
	out = append(out, segment...)
	return append(out, raw[2:]...)
}

func TestAvatarUpload(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")

	upload := func(contentType string, body []byte) *testkit.Response {
		c.Header.Set("Content-Type", contentType)
		defer c.Header.Del("Content-Type")
		return c.Do(http.MethodPut, "/me/avatar", body)
	}

	// A landscape photo that the phone marked "rotate 90° clockwise to view".
	var me apigen.Me
	upload("image/jpeg", jpegWithOrientation(t, 1200, 800, 6)).OK(200).Into(&me)
	if me.User.AvatarUrl == nil || !strings.HasPrefix(*me.User.AvatarUrl, "https://media.example.test/avatars/"+c.UserID.String()+"/") {
		t.Fatalf("avatar_url = %v", me.User.AvatarUrl)
	}
	key := strings.TrimPrefix(*me.User.AvatarUrl, "https://media.example.test/")
	stored, ok := app.Blobs.Bytes(key)
	if !ok {
		t.Fatalf("nothing stored under %s", key)
	}
	img, format, err := image.Decode(bytes.NewReader(stored))
	if err != nil || format != "jpeg" {
		t.Fatalf("stored avatar: %v (%s)", err, format)
	}
	// Scaled to 512 on the long side and turned upright: now portrait, red half on top.
	if b := img.Bounds(); b.Dx() != 341 || b.Dy() != 512 {
		t.Errorf("stored size %dx%d, want 341x512", b.Dx(), b.Dy())
	}
	top, _, bottomBlue, _ := img.At(170, 60).RGBA()
	_, _, bb, _ := img.At(170, 450).RGBA()
	if top>>8 < 150 || bb>>8 < 150 {
		t.Errorf("orientation not applied: top red=%d, bottom blue=%d (%d)", top>>8, bb>>8, bottomBlue>>8)
	}
	if bytes.Contains(stored, []byte("Exif")) {
		t.Error("metadata survived re-encoding")
	}

	// A new picture replaces the old one in storage too.
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 64, 64))); err != nil {
		t.Fatal(err)
	}
	var second apigen.Me
	upload("image/png", pngBuf.Bytes()).OK(200).Into(&second)
	if *second.User.AvatarUrl == *me.User.AvatarUrl || app.Blobs.Len() != 1 {
		t.Errorf("after replacing: url changed=%v, objects=%d", *second.User.AvatarUrl != *me.User.AvatarUrl, app.Blobs.Len())
	}

	upload("image/jpeg", []byte("this is not a picture")).Fails(422, "image_invalid")
	upload("text/plain", []byte("hello")).Fails(415, "unsupported_media_type")
	upload("image/jpeg", make([]byte, 5<<20+1)).Fails(413, "payload_too_large")

	var removed apigen.Me
	c.Do(http.MethodDelete, "/me/avatar", nil).OK(200).Into(&removed)
	if removed.User.AvatarUrl != nil || app.Blobs.Len() != 0 {
		t.Errorf("after delete: url=%v objects=%d", removed.User.AvatarUrl, app.Blobs.Len())
	}
}

// Without a public bucket or a CDN, the server hands the pictures out itself.
func TestProfilePicturesCanBeServedByTheAPI(t *testing.T) {
	app := testkit.NewApp(t, testkit.WithConfig(func(c *config.Config) {
		c.MediaServedByAPI, c.MediaPublicBaseURL = true, "https://api.example.test/media"
	}))
	c := app.Client()
	c.SignIn("")
	c.Header.Set("Content-Type", "image/jpeg")
	var me apigen.Me
	c.Do(http.MethodPut, "/me/avatar", jpegWithOrientation(t, 640, 480, 1)).OK(200).Into(&me)
	c.Header.Del("Content-Type")
	if me.User.AvatarUrl == nil || !strings.HasPrefix(*me.User.AvatarUrl, "https://api.example.test/media/avatars/") {
		t.Fatalf("avatar_url = %v", me.User.AvatarUrl)
	}
	path := strings.TrimPrefix(*me.User.AvatarUrl, "https://api.example.test")

	// Anyone with the address gets the picture, as from a bucket: no sign-in needed.
	anyone := app.Client()
	res := anyone.Raw(http.MethodGet, path, nil).OK(200)
	img, format, err := image.Decode(bytes.NewReader(res.Body))
	if err != nil || format != "jpeg" || img.Bounds().Dx() != 512 {
		t.Fatalf("served picture: %v (%s)", err, format)
	}
	if got := res.Header.Get("Content-Type"); got != "image/jpeg" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := res.Header.Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("Cache-Control = %q", got)
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("the picture may be sniffed as something else")
	}

	// Nothing else can be fetched this way: not a picture that does not exist, not another
	// kind of key, not a path that climbs out.
	other := "/media/avatars/" + c.UserID.String() + "/" + c.UserID.String() + ".jpg"
	for _, bad := range []string{other, "/media/avatars/x.jpg", "/media/reports/secret.pdf", "/media/avatars/../../etc/passwd", "/media/"} {
		if status := anyone.Raw(http.MethodGet, bad, nil).Status; status != 404 {
			t.Errorf("GET %s = %d, want 404", bad, status)
		}
	}
	// Removing the picture removes it here too.
	c.Do(http.MethodDelete, "/me/avatar", nil).OK(200)
	if status := anyone.Raw(http.MethodGet, path, nil).Status; status != 404 {
		t.Errorf("after deleting the picture: %d", status)
	}
}

// By default the pictures come from the bucket, and the server has no such route.
func TestTheAPIServesNoPicturesUnlessAsked(t *testing.T) {
	app := testkit.NewApp(t)
	if status := app.Client().Raw(http.MethodGet, "/media/avatars/x/y.jpg", nil).Status; status != 404 {
		t.Errorf("GET /media without MEDIA_SERVED_BY_API = %d", status)
	}
}
