package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
)

// Contract checks responses against the OpenAPI document the clients are generated from.
// Both the in-process API tests and the end-to-end suite run every response through it,
// so the server cannot drift from the contract without a test failing.
type Contract struct {
	router routers.Router
}

// NewContract loads the embedded OpenAPI document.
func NewContract() (*Contract, error) {
	spec, err := apigen.GetSpec()
	if err != nil {
		return nil, err
	}
	spec.Servers = nil
	router, err := gorillamux.NewRouter(spec)
	if err != nil {
		return nil, err
	}
	return &Contract{router: router}, nil
}

// Check validates one exchange: the status must be documented for the operation, and
// headers and body must match its schema. A request to a path the contract does not know
// (deliberate 404 and 405 tests) must still be answered with the error envelope.
func (c *Contract) Check(req *http.Request, status int, header http.Header, body []byte) error {
	probe := req.Clone(context.Background())
	probe.URL.Path = strings.TrimPrefix(probe.URL.Path, server.APIPrefix)
	probe.URL.RawPath = ""
	route, pathParams, err := c.router.FindRoute(probe)
	if err != nil {
		var env apigen.Error
		if json.Unmarshal(body, &env) != nil || env.Code == "" || env.RequestId == "" {
			return fmt.Errorf("not in the contract, and the answer is not an error envelope")
		}
		return nil
	}
	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: probe, PathParams: pathParams, Route: route},
		Status:                 status,
		Header:                 header,
		Options:                &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	}
	input.SetBodyBytes(body)
	if err := openapi3filter.ValidateResponse(context.Background(), input); err != nil {
		return fmt.Errorf("response does not match the OpenAPI contract: %w", err)
	}
	return nil
}
