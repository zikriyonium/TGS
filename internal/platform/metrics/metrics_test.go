package metrics

import (
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestExposition(t *testing.T) {
	r := NewRegistry()

	requests := must(r.NewCounterVec("app_requests_total", "Requests handled.", "method", "code"))
	requests.With("GET", "200").Add(2)
	requests.With("POST", "500").Inc()

	temperature := must(r.NewGaugeVec("app_temperature", "Temperature."))
	temperature.With().Set(21.5)
	temperature.With().Add(-1.5)

	latency := must(r.NewHistogramVec("app_latency_seconds", "Latency.", []float64{0.1, 1}, "route"))
	latency.With("/a").Observe(0.0625)
	latency.With("/a").Observe(0.5)
	latency.With("/a").Observe(5)

	out := r.Gather()

	blocks := []string{
		"# HELP app_latency_seconds Latency.\n# TYPE app_latency_seconds histogram\n" +
			"app_latency_seconds_bucket{route=\"/a\",le=\"0.1\"} 1\n" +
			"app_latency_seconds_bucket{route=\"/a\",le=\"1\"} 2\n" +
			"app_latency_seconds_bucket{route=\"/a\",le=\"+Inf\"} 3\n" +
			"app_latency_seconds_sum{route=\"/a\"} 5.5625\n" +
			"app_latency_seconds_count{route=\"/a\"} 3\n",
		"# HELP app_requests_total Requests handled.\n# TYPE app_requests_total counter\n" +
			"app_requests_total{method=\"GET\",code=\"200\"} 2\n" +
			"app_requests_total{method=\"POST\",code=\"500\"} 1\n",
		"# HELP app_temperature Temperature.\n# TYPE app_temperature gauge\napp_temperature 20\n",
	}
	last := -1
	for _, block := range blocks {
		i := strings.Index(out, block)
		if i < 0 {
			t.Fatalf("the output lacks this block:\n%s\nfull output:\n%s", block, out)
		}
		if i < last {
			t.Fatalf("families must be ordered by name; this block is out of order:\n%s", block)
		}
		last = i
	}
	if !strings.Contains(out, "# TYPE tgs_metrics_dropped_total counter\n") {
		t.Fatal("the registry must always describe tgs_metrics_dropped_total")
	}
}

func TestLabelAndHelpEscaping(t *testing.T) {
	r := NewRegistry()
	c := must(r.NewCounterVec("esc_total", "A \\ help\nwith a new line.", "v"))
	c.With("a\"b\\c\nd").Inc()

	out := r.Gather()
	if !strings.Contains(out, "# HELP esc_total A \\\\ help\\nwith a new line.\n") {
		t.Errorf("help text not escaped:\n%s", out)
	}
	if !strings.Contains(out, "esc_total{v=\"a\\\"b\\\\c\\nd\"} 1\n") {
		t.Errorf("label value not escaped:\n%s", out)
	}
}

func TestNumbersAreIgnoredWhenTheyMakeNoSense(t *testing.T) {
	r := NewRegistry()
	c := must(r.NewCounterVec("c_total", "c")).With()
	c.Add(-5)
	c.Add(math.NaN())
	c.Add(math.Inf(1))
	c.Add(0)
	c.Add(2)
	if c.Value() != 2 {
		t.Errorf("counter = %v, want 2", c.Value())
	}

	g := must(r.NewGaugeVec("g", "g")).With()
	g.Set(3)
	g.Set(math.NaN())
	g.Add(math.Inf(-1))
	g.Dec()
	if g.Value() != 2 {
		t.Errorf("gauge = %v, want 2", g.Value())
	}

	h := must(r.NewHistogramVec("h_seconds", "h", []float64{1})).With()
	h.Observe(math.NaN())
	h.Observe(math.Inf(1))
	h.Observe(0.5)
	if out := r.Gather(); !strings.Contains(out, "h_seconds_count 1\n") || !strings.Contains(out, "h_seconds_sum 0.5\n") {
		t.Errorf("only the finite observation may count:\n%s", out)
	}
}

func TestInvalidDefinitionsAreRefused(t *testing.T) {
	r := NewRegistry()
	for _, name := range []string{"", "1bad", "bad-name", "has space", "__reserved"} {
		if _, err := r.NewCounterVec(name, "x"); apperr.CodeOf(err) != "metrics_invalid" {
			t.Errorf("name %q: err = %v", name, err)
		}
	}
	for _, labels := range [][]string{{"bad-label"}, {"le"}, {"__x"}, {"a", "a"}, {""}, {"a", "b", "c", "d", "e", "f", "g", "h", "i"}} {
		if _, err := r.NewCounterVec("ok_total", "x", labels...); apperr.CodeOf(err) != "metrics_invalid" {
			t.Errorf("labels %v: err = %v", labels, err)
		}
	}
	for _, buckets := range [][]float64{nil, {}, {2, 1}, {1, 1}, {math.NaN()}, {1, math.Inf(1)}} {
		if _, err := r.NewHistogramVec("hist", "x", buckets); apperr.CodeOf(err) != "metrics_invalid" {
			t.Errorf("buckets %v: err = %v", buckets, err)
		}
	}

	if _, err := r.NewCounterVec("dup_total", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.NewGaugeVec("dup_total", "x"); apperr.CodeOf(err) != "metrics_exists" || apperr.KindOf(err) != apperr.KindConflict {
		t.Errorf("a name used twice: %v", err)
	}
	if _, err := r.NewCounterVec("tgs_metrics_dropped_total", "x"); apperr.CodeOf(err) != "metrics_exists" {
		t.Errorf("the internal name is taken: %v", err)
	}
	if err := r.NewFuncVec("fv", "x", "histogram", nil, func() []FuncSample { return nil }); apperr.CodeOf(err) != "metrics_invalid" {
		t.Errorf("a function family of another type: %v", err)
	}
	if err := r.NewFuncVec("fv2", "x", TypeGauge, nil, nil); apperr.CodeOf(err) != "metrics_invalid" {
		t.Errorf("a function family without a function: %v", err)
	}
	if err := r.NewGaugeFunc("fv3", "x", nil); apperr.CodeOf(err) != "metrics_invalid" {
		t.Errorf("a gauge without a function: %v", err)
	}
}

func TestWrongLabelCountIsDroppedWithoutPanic(t *testing.T) {
	r := NewRegistry()
	c := must(r.NewCounterVec("two_total", "x", "a", "b"))

	c.With("only-one").Inc()
	c.With("x", "y", "z").Inc()
	c.With("x", "y").Inc()

	out := r.Gather()
	if !strings.Contains(out, "two_total{a=\"x\",b=\"y\"} 1\n") || strings.Contains(out, "only-one") {
		t.Errorf("only the call with the right labels may show:\n%s", out)
	}
	if !strings.Contains(out, "tgs_metrics_dropped_total{reason=\"wrong_label_count\"} 2\n") {
		t.Errorf("the two wrong calls must be counted as dropped:\n%s", out)
	}
}

func TestTheNumberOfSeriesIsLimited(t *testing.T) {
	r := NewRegistry()
	c := must(r.NewCounterVec("cap_total", "x", "id"))
	for i := 0; i < MaxSeriesPerFamily+5; i++ {
		c.With(strconv.Itoa(i)).Inc()
	}
	c.With("0").Inc()

	out := r.Gather()
	if got := strings.Count(out, "\ncap_total{"); got != MaxSeriesPerFamily {
		t.Errorf("series = %d, want %d", got, MaxSeriesPerFamily)
	}
	if !strings.Contains(out, "tgs_metrics_dropped_total{reason=\"too_many_series\"} 5\n") {
		t.Errorf("the five series over the limit must be counted as dropped")
	}
	if !strings.Contains(out, "cap_total{id=\"0\"} 2\n") {
		t.Errorf("a series that exists must keep counting when the family is full")
	}
}

func TestFunctionFamilies(t *testing.T) {
	r := NewRegistry()
	if err := r.NewGaugeFunc("answer", "The answer.", func() float64 { return 42 }); err != nil {
		t.Fatal(err)
	}
	if err := r.NewCounterFunc("things_total", "Things.", func() float64 { return 7 }); err != nil {
		t.Fatal(err)
	}
	err := r.NewFuncVec("jobs_total", "Jobs.", TypeCounter, []string{"job"}, func() []FuncSample {
		return []FuncSample{{Values: []string{"b"}, Value: 2}, {Values: []string{"a"}, Value: 1}, {Values: []string{"x", "y"}, Value: 9}}
	})
	if err != nil {
		t.Fatal(err)
	}
	err = r.NewFuncVec("broken", "A function that panics.", TypeGauge, nil, func() []FuncSample { panic("boom") })
	if err != nil {
		t.Fatal(err)
	}

	out := r.Gather()
	for _, want := range []string{"# TYPE answer gauge\nanswer 42\n", "# TYPE things_total counter\nthings_total 7\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	a, b := strings.Index(out, "jobs_total{job=\"a\"} 1\n"), strings.Index(out, "jobs_total{job=\"b\"} 2\n")
	if a < 0 || b < 0 || a > b {
		t.Errorf("function series must be present and ordered by their labels:\n%s", out)
	}
	if strings.Contains(out, "job=\"x\"") {
		t.Errorf("a sample with the wrong number of labels must be left out:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE broken gauge\n") {
		t.Errorf("a panicking function must not break the page:\n%s", out)
	}
}

func TestConcurrentUse(t *testing.T) {
	r := NewRegistry()
	c := must(r.NewCounterVec("busy_total", "x", "worker"))
	h := must(r.NewHistogramVec("busy_seconds", "x", []float64{1, 10}))

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				c.With("shared").Inc()
				c.With(strconv.Itoa(w)).Inc()
				h.With().Observe(0.5)
				if i%250 == 0 {
					_ = r.Gather()
				}
			}
		}()
	}
	wg.Wait()

	if got := c.With("shared").Value(); got != 8000 {
		t.Fatalf("shared counter = %v, want 8000", got)
	}
	out := r.Gather()
	if !strings.Contains(out, "busy_seconds_count 8000\n") || !strings.Contains(out, "busy_seconds_sum 4000\n") {
		t.Fatalf("histogram lost observations:\n%s", out)
	}
}

func TestHandler(t *testing.T) {
	r := NewRegistry()
	must(r.NewCounterVec("served_total", "x")).With().Inc()

	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d, headers %v", rec.Code, rec.Header())
	}
	if rec.Body.String() != r.Gather() || !strings.Contains(rec.Body.String(), "served_total 1\n") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestFormatFloat(t *testing.T) {
	tests := map[float64]string{1: "1", 0.5: "0.5", 2.5: "2.5", 1e6: "1e+06", 0: "0", -3: "-3", math.Inf(1): "+Inf", math.Inf(-1): "-Inf"}
	for in, want := range tests {
		if got := formatFloat(in); got != want {
			t.Errorf("formatFloat(%v) = %q, want %q", in, got, want)
		}
	}
	if formatFloat(math.NaN()) != "NaN" {
		t.Error("formatFloat(NaN) is wrong")
	}
}

var _ = regexp.MustCompile
