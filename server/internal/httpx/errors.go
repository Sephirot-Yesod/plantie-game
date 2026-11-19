// Package httpx is the HTTP plumbing shared by all handlers: the error envelope,
// request-scoped information, middleware and cursor helpers.
package httpx

import (
	"fmt"
	"net/http"
)

// APIError is the only way a handler reports a failure the client should see.
// It becomes {"code", "detail", "params"?, "request_id"} on the wire:
//
//   - Code is stable lower_snake_case and is what clients branch on and localise by.
//   - detail is looked up from the translations catalog ("srv.error.<code>") in the
//     request's language; Detail below is only a fallback.
//   - Cause is logged and never sent.
type APIError struct {
	Status int
	Code   string
	Params map[string]any
	Detail string
	Cause  error
}

func (e *APIError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s (%d): %v", e.Code, e.Status, e.Cause)
	}
	return fmt.Sprintf("%s (%d)", e.Code, e.Status)
}

// Unwrap exposes the cause to errors.Is / errors.As.
func (e *APIError) Unwrap() error { return e.Cause }

// Err builds an APIError.
func Err(status int, code string) *APIError { return &APIError{Status: status, Code: code} }

// With adds one parameter and returns the same error for chaining.
func (e *APIError) With(key string, value any) *APIError {
	if e.Params == nil {
		e.Params = map[string]any{}
	}
	e.Params[key] = value
	return e
}

// Because records the underlying error for the log.
func (e *APIError) Because(cause error) *APIError {
	e.Cause = cause
	return e
}

// Codes used in more than one package. Domain-specific codes live next to their domain.
const (
	CodeInvalidRequest       = "invalid_request"
	CodeMalformedRequest     = "malformed_request"
	CodeUnauthorized         = "unauthorized"
	CodeTokenExpired         = "token_expired"
	CodeForbidden            = "forbidden"
	CodeNotFound             = "not_found"
	CodeMethodNotAllowed     = "method_not_allowed"
	CodePayloadTooLarge      = "payload_too_large"
	CodeUnsupportedMediaType = "unsupported_media_type"
	CodeRateLimited          = "rate_limited"
	CodeInternal             = "internal_error"
	CodeUnavailable          = "service_unavailable"
)

// Field describes one invalid input for invalid_request errors.
type Field struct {
	In      string `json:"in"`    // body | query | path | header
	Field   string `json:"field"` // dotted path, e.g. "readings.3.temperature_c"
	Message string `json:"message"`
}

// NotFound is the answer for anything that does not exist or is not the caller's.
func NotFound() *APIError { return Err(http.StatusNotFound, CodeNotFound) }

// Unauthorized means no valid credentials were presented.
func Unauthorized() *APIError { return Err(http.StatusUnauthorized, CodeUnauthorized) }

// Forbidden means the caller is known but may not do this.
func Forbidden() *APIError { return Err(http.StatusForbidden, CodeForbidden) }

// Internal wraps an unexpected error. The cause goes to the log only.
func Internal(cause error) *APIError {
	return Err(http.StatusInternalServerError, CodeInternal).Because(cause)
}

// Invalid reports invalid input fields (422).
func Invalid(fields ...Field) *APIError {
	if fields == nil {
		fields = []Field{}
	}
	return Err(http.StatusUnprocessableEntity, CodeInvalidRequest).With("fields", fields)
}

// InvalidField is shorthand for one invalid body field.
func InvalidField(field, message string) *APIError {
	return Invalid(Field{In: "body", Field: field, Message: message})
}

// RateLimited reports a limit with the number of seconds until a retry can succeed.
func RateLimited(code string, retryAfterSeconds int) *APIError {
	if retryAfterSeconds < 1 {
		retryAfterSeconds = 1
	}
	return Err(http.StatusTooManyRequests, code).With("retry_after_s", retryAfterSeconds)
}
