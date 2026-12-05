// Package openapi embeds the OpenAPI contract of the public API so the server
// can serve it and tests can check it against the domain code.
package openapi

import _ "embed"

//go:embed v1.json
var specV1 []byte

// V1 returns a copy of the OpenAPI 3.0 document (JSON) of API version 1.
func V1() []byte {
	return append([]byte(nil), specV1...)
}
