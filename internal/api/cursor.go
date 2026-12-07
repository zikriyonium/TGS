package api

import (
	"encoding/base64"
	"encoding/json"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const maxCursorLength = 512

const maxCursorValueLength = 256

type cursorBody struct {
	K string `json:"k"`
	V string `json:"v"`
}

// encodeCursor builds an opaque cursor for a list of the given kind. The
// kind stops a cursor from one list being used with another.
func encodeCursor(kind, value string) string {
	raw, _ := json.Marshal(cursorBody{K: kind, V: value})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeCursor returns the value inside a cursor of the given kind.
func decodeCursor(kind, cursor string) (string, error) {
	if len(cursor) == 0 || len(cursor) > maxCursorLength {
		return "", errCursorInvalid()
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", errCursorInvalid()
	}
	var body cursorBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", errCursorInvalid()
	}
	if body.K != kind || body.V == "" || len(body.V) > maxCursorValueLength {
		return "", errCursorInvalid()
	}
	return body.V, nil
}

func errCursorInvalid() error {
	return apperr.New(apperr.KindInvalid, "cursor_invalid", "cursor is not valid for this list")
}
