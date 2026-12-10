package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/api/openapi"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var specUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func loadSpec(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(openapi.V1(), &doc); err != nil {
		t.Fatalf("the OpenAPI contract is not valid JSON: %v", err)
	}
	return doc
}

func resolveRef(doc map[string]any, ref string) (map[string]any, bool) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, false
	}
	var cur any = doc
	for _, part := range strings.Split(ref[2:], "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	m, ok := cur.(map[string]any)
	return m, ok
}

// validateSchema checks value against the JSON schema subset used by the
// contract and appends a message for every problem.
func validateSchema(doc, schema map[string]any, value any, path string, problems *[]string) {
	add := func(format string, args ...any) {
		*problems = append(*problems, path+": "+fmt.Sprintf(format, args...))
	}

	if ref, ok := schema["$ref"].(string); ok {
		target, found := resolveRef(doc, ref)
		if !found {
			add("cannot resolve %s", ref)
			return
		}
		validateSchema(doc, target, value, path, problems)
		return
	}

	if value == nil {
		if nullable, _ := schema["nullable"].(bool); !nullable {
			add("null is not allowed")
		}
		return
	}

	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if e == value {
				found = true
			}
		}
		if !found {
			add("%v is not one of %v", value, enum)
		}
	}

	typ, _ := schema["type"].(string)
	switch typ {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			add("expected an object, got %T", value)
			return
		}
		props, _ := schema["properties"].(map[string]any)
		if required, ok := schema["required"].([]any); ok {
			for _, r := range required {
				if _, present := obj[r.(string)]; !present {
					add("required field %q is missing", r)
				}
			}
		}
		for key, v := range obj {
			if sub, known := props[key].(map[string]any); known {
				validateSchema(doc, sub, v, path+"."+key, problems)
				continue
			}
			switch extra := schema["additionalProperties"].(type) {
			case bool:
				if !extra {
					add("unexpected field %q", key)
				}
			case map[string]any:
				validateSchema(doc, extra, v, path+"."+key, problems)
			}
		}

	case "array":
		arr, ok := value.([]any)
		if !ok {
			add("expected an array, got %T", value)
			return
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, v := range arr {
				validateSchema(doc, items, v, fmt.Sprintf("%s[%d]", path, i), problems)
			}
		}

	case "string":
		s, ok := value.(string)
		if !ok {
			add("expected a string, got %T", value)
			return
		}
		if n, ok := schema["minLength"].(float64); ok && float64(utf8.RuneCountInString(s)) < n {
			add("shorter than %v", n)
		}
		if n, ok := schema["maxLength"].(float64); ok && float64(utf8.RuneCountInString(s)) > n {
			add("longer than %v", n)
		}
		if p, ok := schema["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(s) {
			add("%q does not match %s", s, p)
		}
		switch schema["format"] {
		case "uuid":
			if !specUUID.MatchString(s) {
				add("%q is not a UUID", s)
			}
		case "date-time":
			if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
				add("%q is not an RFC 3339 date-time", s)
			}
		}

	case "integer", "number":
		f, ok := value.(float64)
		if !ok {
			add("expected a number, got %T", value)
			return
		}
		if typ == "integer" && f != float64(int64(f)) {
			add("%v is not an integer", f)
		}
		if n, ok := schema["minimum"].(float64); ok && f < n {
			add("%v is below the minimum %v", f, n)
		}
		if n, ok := schema["maximum"].(float64); ok && f > n {
			add("%v is above the maximum %v", f, n)
		}

	case "boolean":
		if _, ok := value.(bool); !ok {
			add("expected a boolean, got %T", value)
		}
	}
}

// responseSchema finds the schema the contract promises for a response.
func responseSchema(doc map[string]any, method, template string, status int) (schema map[string]any, hasBody bool, found bool) {
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths[template].(map[string]any)
	op, _ := item[strings.ToLower(method)].(map[string]any)
	responses, _ := op["responses"].(map[string]any)
	resp, ok := responses[fmt.Sprint(status)].(map[string]any)
	if !ok {
		return nil, false, false
	}
	if ref, ok := resp["$ref"].(string); ok {
		resp, ok = resolveRef(doc, ref)
		if !ok {
			return nil, false, false
		}
	}
	content, _ := resp["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, _ = media["schema"].(map[string]any)
	return schema, schema != nil, true
}

func TestSchemaValidatorCatchesProblems(t *testing.T) {
	doc := loadSpec(t)
	schema, _ := resolveRef(doc, "#/components/schemas/LatestReading")

	good := `{"station_id":"018f0000-0000-7000-8000-000000000001","received_at":"2026-12-04T09:31:00Z",
		"device_time":"2026-12-04T09:30:58Z","clock_synced":true,"calibration_version":2,"simulated":true,
		"values":{"temperature_c":27.5},"faulted":[],"age_seconds":12}`
	bad := map[string]string{
		"missing field":      strings.Replace(good, `"age_seconds":12`, `"x":1`, 1),
		"wrong type":         strings.Replace(good, `"clock_synced":true`, `"clock_synced":"yes"`, 1),
		"not a uuid":         strings.Replace(good, "018f0000-0000-7000-8000-000000000001", "nope", 1),
		"not a date":         strings.Replace(good, "2026-12-04T09:31:00Z", "yesterday", 1),
		"unknown metric":     strings.Replace(good, `"temperature_c":27.5`, `"wind_kmh":5`, 1),
		"negative age":       strings.Replace(good, `"age_seconds":12`, `"age_seconds":-1`, 1),
		"fractional integer": strings.Replace(good, `"age_seconds":12`, `"age_seconds":1.5`, 1),
		"null not allowed":   strings.Replace(good, `"simulated":true`, `"simulated":null`, 1),
		"bad faulted metric": strings.Replace(good, `"faulted":[]`, `"faulted":["wind_kmh"]`, 1),
	}

	check := func(raw string) []string {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("test data is not JSON: %v", err)
		}
		var problems []string
		validateSchema(doc, schema, v, "$", &problems)
		return problems
	}

	if problems := check(good); len(problems) != 0 {
		t.Fatalf("a valid reading was rejected: %v", problems)
	}
	for name, raw := range bad {
		if len(check(raw)) == 0 {
			t.Errorf("%s: the validator accepted an invalid reading", name)
		}
	}
}

func TestEverySpecRouteIsImplemented(t *testing.T) {
	h := newHarness(t)
	doc := loadSpec(t)
	paths, _ := doc["paths"].(map[string]any)

	count := 0
	for template, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		for method := range item {
			count++
			target := strings.NewReplacer("{stationId}", stationA, "{pushTokenId}", "00000000-0000-4000-8000-0000000000ff", "{alertId}", "00000000-0000-4000-8000-0000000000fe").Replace(template)
			body := ""
			if strings.ToUpper(method) == http.MethodPost {
				body = `{"token":"route-check","platform":"android"}`
			}

			resp := h.do("admin", strings.ToUpper(method), target, body)
			if resp.code == http.StatusMethodNotAllowed || strings.Contains(string(resp.body), "route_not_found") {
				t.Errorf("%s %s is in the contract but not implemented (status %d)", strings.ToUpper(method), template, resp.code)
			}

			noAuth := h.do("", strings.ToUpper(method), target, body)
			if noAuth.code != http.StatusUnauthorized {
				t.Errorf("%s %s without credentials gave %d, want 401", strings.ToUpper(method), template, noAuth.code)
			}
		}
	}
	if count != 10 {
		t.Errorf("the contract has %d operations, this test expected 10: update the handlers and this test together", count)
	}
}

func TestSpecAndHandlersAgreeOnMetricNames(t *testing.T) {
	doc := loadSpec(t)
	values, _ := resolveRef(doc, "#/components/schemas/ReadingValues")
	props, _ := values["properties"].(map[string]any)
	for _, m := range telemetry.AllMetrics() {
		if _, ok := props[string(m)]; !ok {
			t.Errorf("metric %s is missing from the ReadingValues schema", m)
		}
	}
}
