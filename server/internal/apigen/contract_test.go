package apigen

import (
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
)

// The OpenAPI document is what the Swift client is generated from. These rules keep it
// friendly to swift-openapi-generator and keep the conventions in doc/API.md true.
func TestContractRules(t *testing.T) {
	spec, err := GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	if spec.OpenAPI != "3.0.3" {
		t.Errorf("openapi = %s", spec.OpenAPI)
	}

	operations := 0
	ids := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			operations++
			where := method + " " + path
			if op.OperationID == "" || ids[op.OperationID] {
				t.Errorf("%s: operationId missing or not unique (%q)", where, op.OperationID)
			}
			ids[op.OperationID] = true
			if len(op.Tags) != 1 {
				t.Errorf("%s: exactly one tag expected, got %v", where, op.Tags)
			}
			// Every operation documents the shared error envelope as its default response.
			def := op.Responses.Default()
			if def == nil || def.Ref != "#/components/responses/Error" {
				t.Errorf("%s: default response must be #/components/responses/Error", where)
			}
			successes := 0
			for status := range op.Responses.Map() {
				if strings.HasPrefix(status, "2") {
					successes++
				}
			}
			if successes != 1 {
				t.Errorf("%s: exactly one 2xx response expected, got %d", where, successes)
			}
			// Protected operations name their scheme; public ones have no `security` at all.
			if op.Security != nil {
				for _, req := range *op.Security {
					for scheme := range req {
						if scheme != "bearerAuth" && scheme != "deviceKey" {
							t.Errorf("%s: unknown security scheme %q", where, scheme)
						}
					}
				}
			}
		}
	}
	if operations != 33 {
		t.Errorf("the contract has %d operations; update this number together with doc/API.md", operations)
	}

	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			for status, res := range op.Responses.Map() {
				if res.Value == nil {
					continue
				}
				for _, media := range res.Value.Content {
					if name := usesSchema(media.Schema, acceptsNull, 0); name != "" {
						t.Errorf("%s %s (%s): %s accepts null and must stay request-only", method, path, status, name)
					}
				}
			}
		}
	}

	names := make([]string, 0, len(spec.Components.Schemas))
	for name := range spec.Components.Schemas {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		checkSchema(t, name, spec.Components.Schemas[name], true)
	}
}

// The API never sends null. These two request-only schemas are filled in by device
// firmware, where "null" for a value that was not measured is common, so they accept it.
var acceptsNull = map[string]bool{"ReadingInput": true, "DeviceReport": true}

func checkSchema(t *testing.T, where string, ref *openapi3.SchemaRef, top bool) {
	t.Helper()
	if ref == nil || ref.Value == nil {
		return
	}
	if !top && ref.Ref != "" {
		return // checked where it is defined
	}
	s := ref.Value
	if len(s.AllOf)+len(s.OneOf)+len(s.AnyOf) > 0 {
		t.Errorf("%s: allOf/oneOf/anyOf are not used in this contract (they generate awkward client types)", where)
	}
	if s.Nullable && !acceptsNull[strings.SplitN(where, ".", 2)[0]] {
		t.Errorf("%s: nullable is not used; a field without a value is left out", where)
	}
	if s.AdditionalProperties.Has != nil && !*s.AdditionalProperties.Has {
		t.Errorf("%s: additionalProperties: false would make adding a field a breaking change", where)
	}
	for _, required := range s.Required {
		if _, ok := s.Properties[required]; !ok {
			t.Errorf("%s: required property %q is not defined", where, required)
		}
	}
	for name, prop := range s.Properties {
		// Objects are always named components, never inline, so every client type has a name.
		if prop.Ref == "" && prop.Value != nil && prop.Value.Type.Is("object") && len(prop.Value.Properties) > 0 {
			t.Errorf("%s.%s: inline object; define it under components/schemas", where, name)
		}
		checkSchema(t, where+"."+name, prop, false)
	}
	if s.Items != nil {
		if s.Items.Ref == "" && s.Items.Value != nil && s.Items.Value.Type.Is("object") {
			t.Errorf("%s: array of inline objects; define the item under components/schemas", where)
		}
		checkSchema(t, where+"[]", s.Items, false)
	}
}

// Every string a client can send is constrained by the contract: an enum, a format, or a
// pattern together with a maximum length. Unconstrained text is how control characters
// (PostgreSQL refuses a NUL in text) and megabyte-long names reach the database.
func TestEveryTextInputIsConstrained(t *testing.T) {
	spec, err := GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	check := func(where string, s *openapi3.Schema) {
		switch {
		case len(s.Enum) > 0, s.Format != "":
		case s.Pattern == "":
			problems = append(problems, where+": free text needs a pattern (see SingleLine in api/openapi.yaml)")
		case s.MaxLength == nil:
			problems = append(problems, where+": pattern without maxLength")
		}
	}
	var walk func(where string, ref *openapi3.SchemaRef, depth int)
	walk = func(where string, ref *openapi3.SchemaRef, depth int) {
		if ref == nil || ref.Value == nil || depth > 8 {
			return
		}
		s := ref.Value
		switch {
		case s.Type.Is("string"):
			check(where, s)
		case s.Type.Is("array"):
			walk(where+"[]", s.Items, depth+1)
		case s.Type.Is("object"):
			for name, prop := range s.Properties {
				walk(where+"."+name, prop, depth+1)
			}
		}
	}
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			where := method + " " + path
			for _, p := range append(append(openapi3.Parameters{}, item.Parameters...), op.Parameters...) {
				if p.Value != nil {
					walk(where+" "+p.Value.In+":"+p.Value.Name, p.Value.Schema, 0)
				}
			}
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				if media := op.RequestBody.Value.Content.Get("application/json"); media != nil {
					walk(where+" body", media.Schema, 0)
				}
			}
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

// usesSchema reports the first of the named component schemas that ref refers to, directly
// or through its properties and items.
func usesSchema(ref *openapi3.SchemaRef, names map[string]bool, depth int) string {
	if ref == nil || ref.Value == nil || depth > 8 {
		return ""
	}
	if name := strings.TrimPrefix(ref.Ref, "#/components/schemas/"); name != ref.Ref && names[name] {
		return name
	}
	for _, prop := range ref.Value.Properties {
		if name := usesSchema(prop, names, depth+1); name != "" {
			return name
		}
	}
	return usesSchema(ref.Value.Items, names, depth+1)
}
