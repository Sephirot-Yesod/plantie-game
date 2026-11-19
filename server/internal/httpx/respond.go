package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
)

// Translator returns the text for key in locale with params filled in.
// ok is false when the key exists in no language.
type Translator func(locale, key string, params map[string]any) (text string, ok bool)

// Responder writes error envelopes. One instance is shared by every route so that all
// failures (validation, authentication, handlers, panics) look the same to clients.
type Responder struct {
	Log       *slog.Logger
	Translate Translator
}

type envelope struct {
	Code      string         `json:"code"`
	Detail    string         `json:"detail"`
	Params    map[string]any `json:"params,omitempty"`
	RequestID string         `json:"request_id"`
}

// statusClientClosedRequest is what the access log shows when the caller went away.
const statusClientClosedRequest = 499

// AsAPIError converts any error into the APIError that will be sent.
func AsAPIError(err error) *APIError {
	var ae *APIError
	if errors.As(err, &ae) {
		if ae.Status == http.StatusInternalServerError && unstorableText(ae.Cause) {
			// The contract's patterns keep such text out; this is the net below them, so
			// that what is the caller's mistake can never be reported as the server's.
			return Invalid(Field{In: "request", Field: "", Message: "contains characters that cannot be stored"}).Because(ae.Cause)
		}
		return ae
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return Err(http.StatusRequestEntityTooLarge, CodePayloadTooLarge).With("max_bytes", tooLarge.Limit)
	}
	if errors.Is(err, context.Canceled) {
		return Err(statusClientClosedRequest, "request_cancelled").Because(err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Err(http.StatusServiceUnavailable, CodeUnavailable).Because(err)
	}
	return Internal(err)
}

// unstorableText reports whether the database refused a text value as not valid in its
// encoding: a NUL character, or bytes that are not UTF-8.
func unstorableText(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "22021" || pgErr.Code == "22P05")
}

// Error writes err as an error envelope and logs it.
func (rs *Responder) Error(w http.ResponseWriter, r *http.Request, err error) {
	ae := AsAPIError(err)
	info := Info(r.Context())

	level := slog.LevelDebug
	if ae.Status >= 500 {
		level = slog.LevelError
	}
	if rs.Log != nil && rs.Log.Enabled(r.Context(), level) {
		attrs := []any{"code", ae.Code, "status", ae.Status, "request_id", info.RequestID, "path", r.URL.Path}
		if ae.Cause != nil {
			attrs = append(attrs, "err", ae.Cause.Error())
		}
		rs.Log.Log(r.Context(), level, "request failed", attrs...)
	}

	detail := ""
	if rs.Translate != nil {
		if text, ok := rs.Translate(info.Locale(), "srv.error."+ae.Code, ae.Params); ok {
			detail = text
		}
	}
	if detail == "" {
		detail = ae.Detail
	}
	if detail == "" {
		detail = http.StatusText(ae.Status)
	}
	if detail == "" {
		detail = ae.Code
	}

	if ae.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if ae.Status == http.StatusTooManyRequests {
		if s, ok := retryAfter(ae.Params); ok {
			w.Header().Set("Retry-After", s)
		}
	}
	JSON(w, ae.Status, envelope{Code: ae.Code, Detail: detail, Params: ae.Params, RequestID: info.RequestID})
}

func retryAfter(params map[string]any) (string, bool) {
	switch v := params["retry_after_s"].(type) {
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case float64:
		return strconv.Itoa(int(v)), true
	}
	return "", false
}

// JSON writes v with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		// Only reachable with a value that cannot be encoded: a programming error.
		http.Error(w, fmt.Sprintf(`{"code":%q,"detail":"Internal Server Error","request_id":""}`, CodeInternal), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
