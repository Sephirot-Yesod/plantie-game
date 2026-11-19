package httpx

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/google/uuid"
)

func init() {
	// The validation library checks `format: uuid` only when told how. Canonical form only
	// (36 characters), which is also what the generated code can decode.
	openapi3.DefineStringFormatValidator("uuid", openapi3.NewCallbackValidator(func(value string) error {
		if len(value) != 36 {
			return errors.New("is not a UUID")
		}
		if _, err := uuid.Parse(value); err != nil {
			return errors.New("is not a UUID")
		}
		return nil
	}))
}

// AuthenticateFunc checks one security scheme of the contract (`bearerAuth`, `deviceKey`)
// for a request and records who is calling. It must not read the request body.
type AuthenticateFunc func(r *http.Request, scheme string, pathParams map[string]string) error

// Validator returns the middleware that checks every request against the OpenAPI document
// before a handler runs: unknown path 404, wrong method 405, then authentication for
// operations that declare `security`, then parameters and body (422 with the fields).
//
// Authentication happens here, before anything touches the body, and not in the
// validation library's own hook: the library buffers the whole body before it calls that
// hook. Left to it, anyone could make the server read megabytes without signing in, and a
// body over the size limit would be answered with "not signed in".
func (rs *Responder) Validator(spec *openapi3.T, prefix string, authenticate AuthenticateFunc) (Middleware, error) {
	spec.Servers = nil // operations are matched below the prefix, whatever host serves them
	router, err := gorillamux.NewRouter(spec)
	if err != nil {
		return nil, err
	}
	options := &openapi3filter.Options{
		MultiError: true,
		// Already done by the time the library asks.
		AuthenticationFunc: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, pathParams, err := router.FindRoute(withoutPrefix(r, prefix))
			if err != nil {
				rs.Error(w, r, FromValidation(err, false))
				return
			}
			if err := authenticateRoute(r, route, pathParams, authenticate); err != nil {
				rs.Error(w, r, err)
				return
			}
			input := &openapi3filter.RequestValidationInput{Request: r, PathParams: pathParams, Route: route, Options: options}
			if err := openapi3filter.ValidateRequest(r.Context(), input); err != nil {
				rs.Error(w, r, FromValidation(err, true))
				return
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}

// withoutPrefix returns a shallow copy of r whose path starts where the contract's paths
// start. Only the route lookup uses it; handlers and the validator see the real request.
func withoutPrefix(r *http.Request, prefix string) *http.Request {
	if prefix == "" {
		return r
	}
	u := *r.URL
	u.Path = strings.TrimPrefix(u.Path, prefix)
	if u.RawPath != "" {
		u.RawPath = strings.TrimPrefix(u.RawPath, prefix)
	}
	probe := r.WithContext(r.Context())
	probe.URL = &u
	return probe
}

// authenticateRoute applies the operation's `security`: a list of alternatives, each a set
// of schemes that must all pass. No `security` means a public operation.
func authenticateRoute(r *http.Request, route *routers.Route, pathParams map[string]string, authenticate AuthenticateFunc) error {
	security := route.Operation.Security
	if security == nil {
		security = &route.Spec.Security
	}
	var first error
	for _, requirement := range *security {
		var err error
		for scheme := range requirement {
			if err = authenticate(r, scheme, pathParams); err != nil {
				break
			}
		}
		if err == nil {
			return nil
		}
		if first == nil {
			first = err
		}
	}
	return first
}

// unreadableBody recognises a request body that could not be read at all: over the size
// limit, or the connection broke while it was being sent.
func unreadableBody(err error) *APIError {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return AsAPIError(tooLarge)
	}
	var re *openapi3filter.RequestError
	if errors.As(err, &re) && re.Reason == "reading failed" {
		return Err(http.StatusBadRequest, CodeMalformedRequest).Because(re.Err)
	}
	return nil
}

// FromValidation maps a validator error to an APIError:
// unknown path 404, wrong method 405, a body that could not be read 413 or 400, anything
// wrong with parameters or body 422 with the fields.
func FromValidation(err error, routeMatched bool) *APIError {
	if errors.Is(err, routers.ErrMethodNotAllowed) {
		return Err(http.StatusMethodNotAllowed, CodeMethodNotAllowed)
	}
	if !routeMatched {
		return NotFound()
	}

	var all []error
	flatten(err, &all)

	// The library reads the body while it looks at `security` (authentication itself is
	// over by then, see Validator), so an unreadable body arrives wrapped in a security
	// error. Anything else in there is unexpected and fails closed.
	for _, e := range all {
		var sec *openapi3filter.SecurityRequirementsError
		if errors.As(e, &sec) {
			for _, inner := range sec.Errors {
				var ae *APIError
				if errors.As(inner, &ae) {
					return ae
				}
				if ae := unreadableBody(inner); ae != nil {
					return ae
				}
			}
			return Unauthorized()
		}
	}

	var fields []Field
	for _, e := range all {
		if ae := unreadableBody(e); ae != nil {
			return ae
		}
		var re *openapi3filter.RequestError
		if !errors.As(e, &re) {
			return Internal(e)
		}
		switch {
		case re.Parameter != nil:
			fields = append(fields, Field{In: re.Parameter.In, Field: re.Parameter.Name, Message: parameterMessage(re)})
		case re.RequestBody != nil:
			switch {
			case strings.HasPrefix(re.Reason, "header Content-Type has unexpected value"):
				return Err(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType)
			case re.Reason == "failed to decode request body":
				return Err(http.StatusBadRequest, CodeMalformedRequest)
			case errors.Is(re.Err, openapi3filter.ErrInvalidRequired):
				fields = append(fields, Field{In: "body", Field: "", Message: "a request body is required"})
			default:
				fields = append(fields, bodyFields(re.Err)...)
			}
		default:
			// A request-level refusal the contract did not foresee (for example a body on an
			// operation that takes none).
			fields = append(fields, Field{In: "body", Field: "", Message: "is not valid"})
		}
	}
	return Invalid(fields...)
}

// flatten expands the validator's nested multi-errors into a flat list.
func flatten(err error, out *[]error) {
	var multi openapi3.MultiError
	if me, ok := err.(openapi3.MultiError); ok {
		multi = me
	}
	if multi == nil {
		*out = append(*out, err)
		return
	}
	for _, e := range multi {
		flatten(e, out)
	}
}

func parameterMessage(re *openapi3filter.RequestError) string {
	if errors.Is(re.Err, openapi3filter.ErrInvalidRequired) {
		return "is required"
	}
	if errors.Is(re.Err, openapi3filter.ErrInvalidEmptyValue) {
		return "must not be empty"
	}
	var se *openapi3.SchemaError
	if errors.As(re.Err, &se) && se.Reason != "" {
		return se.Reason
	}
	return "is not valid"
}

var missingProperty = regexp.MustCompile(`^property "([^"]+)" is missing$`)

// bodyFields lists every schema violation in a request body. Messages come from the
// validator's reasons, which never contain the submitted value.
func bodyFields(err error) []Field {
	var out []Field
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if me, ok := e.(openapi3.MultiError); ok {
			for _, inner := range me {
				walk(inner)
			}
			return
		}
		var se *openapi3.SchemaError
		if !errors.As(e, &se) {
			out = append(out, Field{In: "body", Field: "", Message: "is not valid"})
			return
		}
		pointer := se.JSONPointer()
		message := se.Reason
		if m := missingProperty.FindStringSubmatch(se.Reason); m != nil {
			// The validator's pointer already ends with the missing property in current
			// versions; add it only when it does not.
			if len(pointer) == 0 || pointer[len(pointer)-1] != m[1] {
				pointer = append(pointer, m[1])
			}
			message = "is required"
		}
		path := strings.Join(pointer, ".")
		if message == "" {
			message = "is not valid"
		}
		out = append(out, Field{In: "body", Field: path, Message: message})
	}
	walk(err)
	if len(out) == 0 {
		out = append(out, Field{In: "body", Field: "", Message: "is not valid"})
	}
	return out
}
