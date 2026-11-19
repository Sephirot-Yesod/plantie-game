package httpx

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestCursorRoundTrip(t *testing.T) {
	type position struct {
		T  time.Time `json:"t"`
		ID string    `json:"id"`
	}
	in := position{T: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), ID: "abc"}
	var out position
	if err := DecodeCursor(EncodeCursor(in), &out); err != nil || !out.T.Equal(in.T) || out.ID != in.ID {
		t.Errorf("round trip: %+v, %v", out, err)
	}
	err := DecodeCursor("not a cursor!", &out)
	if ae := AsAPIError(err); ae.Status != 422 || ae.Code != CodeInvalidRequest {
		t.Errorf("bad cursor: %v", err)
	}
}

// The contract's patterns keep unstorable text out; if one is ever missing, the database's
// refusal must still come back as the caller's mistake and not as a server error.
func TestUnstorableTextIsTheCallersMistake(t *testing.T) {
	for _, code := range []string{"22021", "22P05"} {
		ae := AsAPIError(Internal(fmt.Errorf("update users: %w", &pgconn.PgError{Code: code, Message: "invalid byte sequence"})))
		if ae.Status != 422 || ae.Code != CodeInvalidRequest || ae.Cause == nil {
			t.Errorf("SQLSTATE %s: %d %s", code, ae.Status, ae.Code)
		}
	}
	if ae := AsAPIError(Internal(&pgconn.PgError{Code: "23505"})); ae.Status != 500 {
		t.Errorf("another database error became %d", ae.Status)
	}
}

func TestStrictCursor(t *testing.T) {
	type position struct {
		T time.Time `json:"t"`
	}
	var out position
	for _, raw := range []string{`{"x":1}`, `{"t":"2026-11-20T10:00:00Z","x":1}`, `[1]`, `"t"`, ``} {
		err := DecodeCursor(base64.RawURLEncoding.EncodeToString([]byte(raw)), &out)
		if ae := AsAPIError(err); err == nil || ae.Status != 422 {
			t.Errorf("cursor %s was accepted", raw)
		}
	}
}

func TestPageLimit(t *testing.T) {
	n := func(v int32) *int32 { return &v }
	if PageLimit(nil, 20, 100) != 20 || PageLimit(n(0), 20, 100) != 20 || PageLimit(n(7), 20, 100) != 7 || PageLimit(n(500), 20, 100) != 100 {
		t.Error("PageLimit is wrong")
	}
}

// The client address decides rate limits, so it must not be spoofable.
func TestClientIP(t *testing.T) {
	req := func(remote string, forwarded ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		for _, f := range forwarded {
			r.Header.Add("X-Forwarded-For", f)
		}
		return r
	}
	cases := []struct {
		name string
		r    *http.Request
		hops int
		want string
	}{
		{"no proxy: the socket address", req("203.0.113.9:4000"), 0, "203.0.113.9"},
		{"no proxy: a forwarded header is ignored", req("203.0.113.9:4000", "1.2.3.4"), 0, "203.0.113.9"},
		{"one proxy: the entry it appended", req("10.0.0.1:1", "198.51.100.7"), 1, "198.51.100.7"},
		{"one proxy: what the caller put in front is ignored", req("10.0.0.1:1", "1.2.3.4, 198.51.100.7"), 1, "198.51.100.7"},
		{"two proxies", req("10.0.0.1:1", "1.2.3.4, 198.51.100.7, 10.0.0.2"), 2, "198.51.100.7"},
		{"fewer entries than proxies: fall back to the socket", req("10.0.0.1:1"), 1, "10.0.0.1"},
		{"garbage entry: fall back to the socket", req("10.0.0.1:1", "not-an-ip"), 1, "10.0.0.1"},
	}
	for _, c := range cases {
		if got := clientIP(c.r, c.hops); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAsAPIError(t *testing.T) {
	if ae := AsAPIError(errors.New("boom")); ae.Status != 500 || ae.Code != CodeInternal || ae.Cause == nil {
		t.Errorf("unknown error: %+v", ae)
	}
	wrapped := errors.Join(errors.New("context"), Err(409, "device_bound_elsewhere"))
	if ae := AsAPIError(wrapped); ae.Status != 409 || ae.Code != "device_bound_elsewhere" {
		t.Errorf("wrapped API error: %+v", ae)
	}
	if ae := AsAPIError(&http.MaxBytesError{Limit: 10}); ae.Status != 413 || ae.Params["max_bytes"] != int64(10) {
		t.Errorf("body too large: %+v", ae)
	}
}

// Internal causes never reach the client; they only go to the log.
func TestErrorEnvelopeHidesTheCause(t *testing.T) {
	rs := &Responder{}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r = r.WithContext(WithInfo(r.Context(), &RequestInfo{RequestID: "req-12345678"}))
	rs.Error(rec, r, Internal(errors.New("pq: password authentication failed for user admin")))
	body := rec.Body.String()
	if rec.Code != 500 || body != `{"code":"internal_error","detail":"Internal Server Error","request_id":"req-12345678"}` {
		t.Errorf("status %d body %s", rec.Code, body)
	}

	rec = httptest.NewRecorder()
	rs.Error(rec, r, RateLimited("otp_cooldown", 42))
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "42" {
		t.Errorf("status %d Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}
