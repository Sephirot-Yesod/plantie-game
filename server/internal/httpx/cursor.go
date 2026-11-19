package httpx

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
)

// Lists use opaque cursors: the client passes back `next_cursor` unchanged. A cursor
// encodes the sort key of the last item returned, so paging stays correct while new rows
// arrive.

// EncodeCursor turns a position into the opaque string sent to clients.
func EncodeCursor(position any) string {
	raw, err := json.Marshal(position)
	if err != nil {
		panic("httpx.EncodeCursor: position is not encodable: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor reads a cursor produced by EncodeCursor. A cursor that does not decode is
// the client's mistake and is reported as an invalid `cursor` query parameter.
func DecodeCursor(cursor string, position any) error {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err == nil {
		// Strict: a cursor with other fields was not made by this endpoint.
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		err = dec.Decode(position)
	}
	if err != nil {
		return Invalid(Field{In: "query", Field: "cursor", Message: "is not a cursor returned by this API"})
	}
	return nil
}

// PageLimit applies the default and the maximum to a requested page size.
func PageLimit(requested *int32, def, max int32) int32 {
	if requested == nil || *requested <= 0 {
		return def
	}
	if *requested > max {
		return max
	}
	return *requested
}
