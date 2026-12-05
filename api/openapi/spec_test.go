package openapi

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

func load(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(V1(), &doc); err != nil {
		t.Fatalf("v1.json is not valid JSON: %v", err)
	}
	return doc
}

func dig(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("path %v: cannot read %q because the parent is not an object", path, p)
		}
		v, ok = m[p]
		if !ok {
			t.Fatalf("path %v: %q is missing", path, p)
		}
	}
	return v
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected an object, got %T", v)
	}
	return m
}

type operation struct {
	path   string
	method string
	body   map[string]any
}

func operations(t *testing.T, doc map[string]any) []operation {
	t.Helper()
	paths := asMap(t, dig(t, doc, "paths"))
	var out []operation
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		item := asMap(t, paths[path])
		for _, method := range slices.Sorted(maps.Keys(item)) {
			out = append(out, operation{path: path, method: method, body: asMap(t, item[method])})
		}
	}
	return out
}

func collectRefs(v any, into map[string]int) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			into[ref]++
		}
		for _, child := range x {
			collectRefs(child, into)
		}
	case []any:
		for _, child := range x {
			collectRefs(child, into)
		}
	}
}

func resolve(doc map[string]any, ref string) (any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	var cur any = doc
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// duplicateKey finds an object key that appears twice in the same JSON
// object. encoding/json silently keeps the last one, which hides mistakes in
// a hand-edited file.
func duplicateKey(data []byte) (key string, found bool, err error) {
	type frame struct {
		isObject  bool
		expectKey bool
		keys      map[string]struct{}
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	var stack []frame
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}

		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			stack = stack[:len(stack)-1]
			if n := len(stack); n > 0 && stack[n-1].isObject {
				stack[n-1].expectKey = true
			}
			continue
		}

		if n := len(stack); n > 0 && stack[n-1].isObject && stack[n-1].expectKey {
			k, _ := tok.(string)
			if _, dup := stack[n-1].keys[k]; dup {
				return k, true, nil
			}
			stack[n-1].keys[k] = struct{}{}
			stack[n-1].expectKey = false
			continue
		}

		if d, ok := tok.(json.Delim); ok {
			stack = append(stack, frame{isObject: d == '{', expectKey: d == '{', keys: make(map[string]struct{})})
			continue
		}

		if n := len(stack); n > 0 && stack[n-1].isObject {
			stack[n-1].expectKey = true
		}
	}
}

func TestDuplicateKeyDetector(t *testing.T) {
	cases := []struct {
		json string
		dup  bool
	}{
		{`{"a":1,"a":2}`, true},
		{`{"a":{"x":1,"x":2}}`, true},
		{`{"a":1,"b":{"a":2}}`, false},
		{`{"a":{"x":1},"b":{"x":2}}`, false},
		{`{"list":[{"k":1},{"k":2}]}`, false},
		{`{"list":[{"k":1,"k":2}]}`, true},
		{`{"a":[1,2,3],"b":"text","c":null,"d":true}`, false},
	}
	for _, c := range cases {
		_, found, err := duplicateKey([]byte(c.json))
		if err != nil || found != c.dup {
			t.Errorf("duplicateKey(%s) = %v, %v; want %v", c.json, found, err, c.dup)
		}
	}
}

func TestSpecHasNoDuplicateKeys(t *testing.T) {
	key, found, err := duplicateKey(V1())
	if err != nil {
		t.Fatalf("v1.json is not valid JSON: %v", err)
	}
	if found {
		t.Fatalf("v1.json contains the duplicate key %q", key)
	}
}

func TestSpecBasics(t *testing.T) {
	doc := load(t)

	if got := dig(t, doc, "openapi"); got != "3.0.3" {
		t.Errorf("openapi = %v, want 3.0.3", got)
	}
	version, _ := dig(t, doc, "info", "version").(string)
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(version) {
		t.Errorf("info.version = %q, want a semantic version", version)
	}
	if title, _ := dig(t, doc, "info", "title").(string); title == "" {
		t.Error("info.title is empty")
	}

	scheme := asMap(t, dig(t, doc, "components", "securitySchemes", "bearerAuth"))
	if scheme["type"] != "http" || scheme["scheme"] != "bearer" || scheme["bearerFormat"] != "JWT" {
		t.Errorf("bearerAuth must be an HTTP bearer JWT scheme, got %v", scheme)
	}

	sec, _ := dig(t, doc, "security").([]any)
	if len(sec) != 1 {
		t.Fatalf("expected exactly one default security requirement, got %v", sec)
	}
	if _, ok := asMap(t, sec[0])["bearerAuth"]; !ok {
		t.Error("the default security requirement must be bearerAuth")
	}
}

func TestAllRefsResolve(t *testing.T) {
	doc := load(t)
	refs := make(map[string]int)
	collectRefs(doc, refs)
	if len(refs) == 0 {
		t.Fatal("the contract has no $ref at all, which is suspicious")
	}
	for ref := range refs {
		if _, ok := resolve(doc, ref); !ok {
			t.Errorf("$ref %q does not resolve", ref)
		}
	}
}

func TestNoUnusedComponents(t *testing.T) {
	doc := load(t)
	refs := make(map[string]int)
	collectRefs(doc, refs)

	for _, kind := range []string{"schemas", "parameters", "responses"} {
		for name := range asMap(t, dig(t, doc, "components", kind)) {
			if refs["#/components/"+kind+"/"+name] == 0 {
				t.Errorf("components.%s.%s is never referenced", kind, name)
			}
		}
	}
}

func TestOperations(t *testing.T) {
	doc := load(t)
	idPattern := regexp.MustCompile(`^[a-z][A-Za-z0-9]*$`)
	seen := make(map[string]string)

	for _, op := range operations(t, doc) {
		name := op.method + " " + op.path

		if !strings.HasPrefix(op.path, "/v1/") {
			t.Errorf("%s: paths must start with /v1/", name)
		}
		switch op.method {
		case "get", "post", "put", "delete":
		default:
			t.Errorf("%s: unexpected HTTP method", name)
		}

		id, _ := op.body["operationId"].(string)
		if !idPattern.MatchString(id) {
			t.Errorf("%s: operationId %q is missing or not camelCase", name, id)
		}
		if other, dup := seen[id]; dup {
			t.Errorf("%s: operationId %q is already used by %s", name, id, other)
		}
		seen[id] = name

		if tags, _ := op.body["tags"].([]any); len(tags) == 0 {
			t.Errorf("%s: no tags", name)
		}
		if summary, _ := op.body["summary"].(string); summary == "" {
			t.Errorf("%s: no summary", name)
		}
		if _, overridden := op.body["security"]; overridden {
			t.Errorf("%s: operations must inherit the default bearerAuth security", name)
		}

		responses := asMap(t, op.body["responses"])
		hasSuccess := false
		for code, raw := range responses {
			switch code[0] {
			case '2':
				hasSuccess = true
				if code == "204" {
					continue
				}
				if _, ok := dig(t, raw, "content", "application/json").(map[string]any); !ok {
					t.Errorf("%s: response %s must have application/json content", name, code)
				}
			case '4', '5':
				ref, _ := asMap(t, raw)["$ref"].(string)
				target, ok := resolve(doc, ref)
				if !ok || !strings.HasPrefix(ref, "#/components/responses/") {
					t.Errorf("%s: error response %s must reference a shared component response", name, code)
					continue
				}
				schemaRef, _ := dig(t, target, "content", "application/json", "schema").(map[string]any)["$ref"].(string)
				if schemaRef != "#/components/schemas/Error" {
					t.Errorf("%s: error response %s must use the Error schema, got %q", name, code, schemaRef)
				}
			default:
				t.Errorf("%s: unexpected response code %s", name, code)
			}
		}
		if !hasSuccess {
			t.Errorf("%s: no 2xx response", name)
		}
		for _, code := range []string{"401", "429", "503"} {
			if _, ok := responses[code]; !ok {
				t.Errorf("%s: missing the shared %s response", name, code)
			}
		}
	}
}

func TestPathParametersAreDeclared(t *testing.T) {
	doc := load(t)
	placeholder := regexp.MustCompile(`\{([^}]+)\}`)

	for _, op := range operations(t, doc) {
		declared := make(map[string]bool)
		params, _ := op.body["parameters"].([]any)
		for _, p := range params {
			m := asMap(t, p)
			if ref, ok := m["$ref"].(string); ok {
				target, found := resolve(doc, ref)
				if !found {
					continue
				}
				m = asMap(t, target)
			}
			if m["in"] == "path" {
				if m["required"] != true {
					t.Errorf("%s %s: path parameter %v must be required", op.method, op.path, m["name"])
				}
				if name, ok := m["name"].(string); ok {
					declared[name] = true
				}
			}
		}
		for _, match := range placeholder.FindAllStringSubmatch(op.path, -1) {
			if !declared[match[1]] {
				t.Errorf("%s %s: path parameter %q is not declared", op.method, op.path, match[1])
			}
		}
	}
}

func TestErrorSchemaMatchesTheServer(t *testing.T) {
	doc := load(t)
	schema := dig(t, doc, "components", "schemas", "Error")

	topRequired, _ := dig(t, schema, "required").([]any)
	if len(topRequired) != 1 || topRequired[0] != "error" {
		t.Errorf("Error must require exactly the error object, got %v", topRequired)
	}
	inner := dig(t, schema, "properties", "error")
	required, _ := dig(t, inner, "required").([]any)
	if len(required) != 2 || required[0] != "code" || required[1] != "message" {
		t.Errorf("error must require code and message, got %v", required)
	}
}

func enumOf(t *testing.T, doc map[string]any, schema string) []string {
	t.Helper()
	raw, _ := dig(t, doc, "components", "schemas", schema, "enum").([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("%s enum contains a non-string value %v", schema, v)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func TestMetricEnumMatchesTheDomain(t *testing.T) {
	var want []string
	for _, m := range telemetry.AllMetrics() {
		want = append(want, string(m))
	}
	slices.Sort(want)

	doc := load(t)
	if got := enumOf(t, doc, "MetricName"); !slices.Equal(got, want) {
		t.Fatalf("MetricName enum = %v, domain metrics = %v", got, want)
	}

	values := asMap(t, dig(t, doc, "components", "schemas", "ReadingValues", "properties"))
	if got := slices.Sorted(maps.Keys(values)); !slices.Equal(got, want) {
		t.Fatalf("ReadingValues properties = %v, domain metrics = %v", got, want)
	}
}

func TestGranularityEnumMatchesTheDomain(t *testing.T) {
	want := []string{string(timeseries.GranularityDay), string(timeseries.GranularityHour)}
	slices.Sort(want)
	if got := enumOf(t, load(t), "Granularity"); !slices.Equal(got, want) {
		t.Fatalf("Granularity enum = %v, domain granularities = %v", got, want)
	}
}

func TestRoleEnumMatchesTheDomain(t *testing.T) {
	want := []string{
		string(authz.RoleDeveloper),
		string(authz.RoleFarmer),
		string(authz.RolePlatformAdmin),
		string(authz.RoleStationAdmin),
	}
	slices.Sort(want)
	if got := enumOf(t, load(t), "RoleName"); !slices.Equal(got, want) {
		t.Fatalf("RoleName enum = %v, domain roles = %v", got, want)
	}
}

func TestListEndpointsAreBounded(t *testing.T) {
	doc := load(t)
	limit := dig(t, doc, "components", "parameters", "Limit", "schema")
	if dig(t, limit, "maximum") == nil || dig(t, limit, "default") == nil {
		t.Fatal("the shared limit parameter needs a maximum and a default")
	}

	for _, op := range operations(t, doc) {
		if op.method != "get" {
			continue
		}
		okSchema := asMap(t, dig(t, op.body, "responses", "200", "content", "application/json", "schema"))
		ref, _ := okSchema["$ref"].(string)
		if !strings.HasSuffix(ref, "Page") {
			continue
		}
		found := false
		params, _ := op.body["parameters"].([]any)
		for _, p := range params {
			if r, _ := asMap(t, p)["$ref"].(string); r == "#/components/parameters/Limit" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s %s returns a page but has no limit parameter", op.method, op.path)
		}
	}
}
