// Package metrics is a small implementation of Prometheus metrics without any
// dependency: counters, gauges, histograms and values read from functions,
// written in the Prometheus text format (version 0.0.4).
//
// A metric family may have at most MaxSeriesPerFamily series. A series that
// would be the next one is not created; the update is counted in
// tgs_metrics_dropped_total instead, so labels built from outside data can
// never use up the memory of the process.
package metrics

import (
	"bytes"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// MaxSeriesPerFamily is the largest number of series of one metric family.
const MaxSeriesPerFamily = 2000

const maxLabels = 8

var namePattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

var labelPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// Type is the kind of a metric whose values come from a function.
type Type string

// TypeCounter is a value that only goes up.
const TypeCounter Type = "counter"

// TypeGauge is a value that goes up and down.
const TypeGauge Type = "gauge"

type family interface {
	familyName() string
	write(b *bytes.Buffer)
}

// Registry holds metric families and writes them out.
type Registry struct {
	mu       sync.Mutex
	families map[string]family
	dropped  *CounterVec
}

// NewRegistry creates a Registry.
func NewRegistry() *Registry {
	r := &Registry{families: make(map[string]family)}
	d := &CounterVec{
		fname: "tgs_metrics_dropped_total",
		help:  "Metric updates that were dropped, by reason.",
		set:   newSeriesSet[Counter](r, []string{"reason"}),
	}
	r.dropped = d
	r.families[d.fname] = d
	return r
}

func (r *Registry) drop(reason string) {
	r.dropped.With(reason).Inc()
}

func invalid(msg string) error {
	return apperr.New(apperr.KindInvalid, "metrics_invalid", msg)
}

func check(name string, labels []string) error {
	if !namePattern.MatchString(name) || strings.HasPrefix(name, "__") {
		return invalid("the metric name " + strconv.Quote(name) + " is not valid")
	}
	if len(labels) > maxLabels {
		return invalid("a metric may have at most 8 labels")
	}
	seen := make(map[string]bool, len(labels))
	for _, l := range labels {
		if !labelPattern.MatchString(l) || strings.HasPrefix(l, "__") || l == "le" {
			return invalid("the label name " + strconv.Quote(l) + " is not valid")
		}
		if seen[l] {
			return invalid("the label name " + strconv.Quote(l) + " is used twice")
		}
		seen[l] = true
	}
	return nil
}

func (r *Registry) add(f family) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.families[f.familyName()]; exists {
		return apperr.New(apperr.KindConflict, "metrics_exists", "a metric named "+f.familyName()+" exists already")
	}
	r.families[f.familyName()] = f
	return nil
}

// Gather writes all metrics in the Prometheus text format. Families are
// ordered by name and series by their label values.
func (r *Registry) Gather() string {
	r.mu.Lock()
	names := make([]string, 0, len(r.families))
	for name := range r.families {
		names = append(names, name)
	}
	sort.Strings(names)
	families := make([]family, 0, len(names))
	for _, name := range names {
		families = append(families, r.families[name])
	}
	r.mu.Unlock()

	var b bytes.Buffer
	for _, f := range families {
		f.write(&b)
	}
	return b.String()
}

// Handler serves the metrics.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(r.Gather()))
	})
}

// ---------------------------------------------------------------- series sets

type entry[T any] struct {
	key    string
	values []string
	metric *T
}

type seriesSet[T any] struct {
	reg    *Registry
	labels []string

	mu    sync.Mutex
	items map[string]*entry[T]
}

func newSeriesSet[T any](reg *Registry, labels []string) *seriesSet[T] {
	return &seriesSet[T]{reg: reg, labels: slices.Clone(labels), items: make(map[string]*entry[T])}
}

// get returns the metric of the series with the given label values and creates
// it if it is new. ok is false when the series cannot exist: the number of
// values is wrong, or the family is full. The update is then counted as
// dropped.
func (s *seriesSet[T]) get(values []string, create func() *T) (m *T, ok bool) {
	if len(values) != len(s.labels) {
		s.reg.drop("wrong_label_count")
		return nil, false
	}
	key := strings.Join(values, "\xff")

	s.mu.Lock()
	defer s.mu.Unlock()
	if e, found := s.items[key]; found {
		return e.metric, true
	}
	if len(s.items) >= MaxSeriesPerFamily {
		s.reg.drop("too_many_series")
		return nil, false
	}
	m = create()
	s.items[key] = &entry[T]{key: key, values: slices.Clone(values), metric: m}
	return m, true
}

func (s *seriesSet[T]) sorted() []*entry[T] {
	s.mu.Lock()
	out := make([]*entry[T], 0, len(s.items))
	for _, e := range s.items {
		out = append(out, e)
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b *entry[T]) int { return strings.Compare(a.key, b.key) })
	return out
}

// -------------------------------------------------------------------- numbers

func addFloat(bits *atomic.Uint64, v float64) {
	for {
		old := bits.Load()
		next := math.Float64bits(math.Float64frombits(old) + v)
		if bits.CompareAndSwap(old, next) {
			return
		}
	}
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Counter is a value that only goes up.
type Counter struct {
	bits atomic.Uint64
}

// Add adds v. A negative or non-finite v is ignored.
func (c *Counter) Add(v float64) {
	if v > 0 && finite(v) {
		addFloat(&c.bits, v)
	}
}

// Inc adds 1.
func (c *Counter) Inc() { c.Add(1) }

// Value returns the current value.
func (c *Counter) Value() float64 { return math.Float64frombits(c.bits.Load()) }

// Gauge is a value that goes up and down.
type Gauge struct {
	bits atomic.Uint64
}

// Set sets the value. A non-finite v is ignored.
func (g *Gauge) Set(v float64) {
	if finite(v) {
		g.bits.Store(math.Float64bits(v))
	}
}

// Add adds v, which may be negative. A non-finite v is ignored.
func (g *Gauge) Add(v float64) {
	if finite(v) {
		addFloat(&g.bits, v)
	}
}

// Inc adds 1.
func (g *Gauge) Inc() { g.Add(1) }

// Dec subtracts 1.
func (g *Gauge) Dec() { g.Add(-1) }

// Value returns the current value.
func (g *Gauge) Value() float64 { return math.Float64frombits(g.bits.Load()) }

// Histogram counts observations in buckets.
type Histogram struct {
	upper  []float64
	counts []atomic.Uint64
	sum    atomic.Uint64
}

func newHistogram(upper []float64) *Histogram {
	return &Histogram{upper: upper, counts: make([]atomic.Uint64, len(upper)+1)}
}

// Observe records a value. A non-finite v is ignored.
func (h *Histogram) Observe(v float64) {
	if !finite(v) {
		return
	}
	h.counts[sort.SearchFloat64s(h.upper, v)].Add(1)
	addFloat(&h.sum, v)
}

// --------------------------------------------------------------------- vectors

// CounterVec is a family of counters that differ in their label values.
type CounterVec struct {
	fname string
	help  string
	set   *seriesSet[Counter]
}

// NewCounterVec registers a counter family.
func (r *Registry) NewCounterVec(name, help string, labels ...string) (*CounterVec, error) {
	if err := check(name, labels); err != nil {
		return nil, err
	}
	v := &CounterVec{fname: name, help: help, set: newSeriesSet[Counter](r, labels)}
	if err := r.add(v); err != nil {
		return nil, err
	}
	return v, nil
}

// With returns the counter for the label values. Wrong values give a counter
// that is not exported.
func (v *CounterVec) With(values ...string) *Counter {
	if m, ok := v.set.get(values, func() *Counter { return &Counter{} }); ok {
		return m
	}
	return &Counter{}
}

func (v *CounterVec) familyName() string { return v.fname }

func (v *CounterVec) write(b *bytes.Buffer) {
	writeHeader(b, v.fname, v.help, "counter")
	for _, e := range v.set.sorted() {
		writeSample(b, v.fname, v.set.labels, e.values, "", "", e.metric.Value())
	}
}

// GaugeVec is a family of gauges that differ in their label values.
type GaugeVec struct {
	fname string
	help  string
	set   *seriesSet[Gauge]
}

// NewGaugeVec registers a gauge family.
func (r *Registry) NewGaugeVec(name, help string, labels ...string) (*GaugeVec, error) {
	if err := check(name, labels); err != nil {
		return nil, err
	}
	v := &GaugeVec{fname: name, help: help, set: newSeriesSet[Gauge](r, labels)}
	if err := r.add(v); err != nil {
		return nil, err
	}
	return v, nil
}

// With returns the gauge for the label values. Wrong values give a gauge that
// is not exported.
func (v *GaugeVec) With(values ...string) *Gauge {
	if m, ok := v.set.get(values, func() *Gauge { return &Gauge{} }); ok {
		return m
	}
	return &Gauge{}
}

func (v *GaugeVec) familyName() string { return v.fname }

func (v *GaugeVec) write(b *bytes.Buffer) {
	writeHeader(b, v.fname, v.help, "gauge")
	for _, e := range v.set.sorted() {
		writeSample(b, v.fname, v.set.labels, e.values, "", "", e.metric.Value())
	}
}

// HistogramVec is a family of histograms that differ in their label values.
type HistogramVec struct {
	fname   string
	help    string
	buckets []float64
	set     *seriesSet[Histogram]
}

// NewHistogramVec registers a histogram family. buckets are the upper bounds
// of the buckets in rising order; the bucket for +Inf is added.
func (r *Registry) NewHistogramVec(name, help string, buckets []float64, labels ...string) (*HistogramVec, error) {
	if err := check(name, labels); err != nil {
		return nil, err
	}
	if len(buckets) == 0 {
		return nil, invalid("a histogram needs at least one bucket")
	}
	for i, ub := range buckets {
		if !finite(ub) || (i > 0 && ub <= buckets[i-1]) {
			return nil, invalid("the buckets must be finite and rise strictly")
		}
	}
	v := &HistogramVec{fname: name, help: help, buckets: slices.Clone(buckets), set: newSeriesSet[Histogram](r, labels)}
	if err := r.add(v); err != nil {
		return nil, err
	}
	return v, nil
}

// With returns the histogram for the label values. Wrong values give a
// histogram that is not exported.
func (v *HistogramVec) With(values ...string) *Histogram {
	if m, ok := v.set.get(values, func() *Histogram { return newHistogram(v.buckets) }); ok {
		return m
	}
	return newHistogram(v.buckets)
}

func (v *HistogramVec) familyName() string { return v.fname }

func (v *HistogramVec) write(b *bytes.Buffer) {
	writeHeader(b, v.fname, v.help, "histogram")
	for _, e := range v.set.sorted() {
		h := e.metric
		var cumulative uint64
		for i, ub := range h.upper {
			cumulative += h.counts[i].Load()
			writeSample(b, v.fname+"_bucket", v.set.labels, e.values, "le", formatFloat(ub), float64(cumulative))
		}
		cumulative += h.counts[len(h.upper)].Load()
		writeSample(b, v.fname+"_bucket", v.set.labels, e.values, "le", "+Inf", float64(cumulative))
		writeSample(b, v.fname+"_sum", v.set.labels, e.values, "", "", math.Float64frombits(h.sum.Load()))
		writeSample(b, v.fname+"_count", v.set.labels, e.values, "", "", float64(cumulative))
	}
}

// ------------------------------------------------------------------- functions

// FuncSample is one series of a family whose values come from a function.
type FuncSample struct {
	Values []string
	Value  float64
}

type funcVec struct {
	fname  string
	help   string
	typ    Type
	labels []string
	fn     func() []FuncSample
}

// NewFuncVec registers a family whose series are read from fn every time the
// metrics are gathered. A sample with the wrong number of label values is left
// out.
func (r *Registry) NewFuncVec(name, help string, typ Type, labels []string, fn func() []FuncSample) error {
	if err := check(name, labels); err != nil {
		return err
	}
	if typ != TypeCounter && typ != TypeGauge {
		return invalid("the type must be counter or gauge")
	}
	if fn == nil {
		return invalid("a function is required")
	}
	return r.add(&funcVec{fname: name, help: help, typ: typ, labels: slices.Clone(labels), fn: fn})
}

// NewGaugeFunc registers a gauge without labels that is read from fn.
func (r *Registry) NewGaugeFunc(name, help string, fn func() float64) error {
	if fn == nil {
		return invalid("a function is required")
	}
	return r.NewFuncVec(name, help, TypeGauge, nil, func() []FuncSample { return []FuncSample{{Value: fn()}} })
}

// NewCounterFunc registers a counter without labels that is read from fn.
func (r *Registry) NewCounterFunc(name, help string, fn func() float64) error {
	if fn == nil {
		return invalid("a function is required")
	}
	return r.NewFuncVec(name, help, TypeCounter, nil, func() []FuncSample { return []FuncSample{{Value: fn()}} })
}

func (f *funcVec) familyName() string { return f.fname }

func (f *funcVec) write(b *bytes.Buffer) {
	writeHeader(b, f.fname, f.help, string(f.typ))

	// A function that panics must not take the whole metrics page down.
	defer func() { _ = recover() }()

	samples := make([]FuncSample, 0)
	for _, s := range f.fn() {
		if len(s.Values) == len(f.labels) {
			samples = append(samples, s)
		}
	}
	slices.SortFunc(samples, func(a, c FuncSample) int {
		return strings.Compare(strings.Join(a.Values, "\xff"), strings.Join(c.Values, "\xff"))
	})
	if len(samples) > MaxSeriesPerFamily {
		samples = samples[:MaxSeriesPerFamily]
	}
	for _, s := range samples {
		writeSample(b, f.fname, f.labels, s.Values, "", "", s.Value)
	}
}

// ---------------------------------------------------------------------- output

func escapeHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, "\n", `\n`)
}

func escapeLabel(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return strings.ReplaceAll(s, "\n", `\n`)
}

func formatFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func writeHeader(b *bytes.Buffer, name, help, typ string) {
	b.WriteString("# HELP " + name + " " + escapeHelp(help) + "\n")
	b.WriteString("# TYPE " + name + " " + typ + "\n")
}

func writeSample(b *bytes.Buffer, name string, labels, values []string, extraName, extraValue string, v float64) {
	b.WriteString(name)
	if len(labels) > 0 || extraName != "" {
		b.WriteByte('{')
		first := true
		for i, l := range labels {
			if !first {
				b.WriteByte(',')
			}
			first = false
			b.WriteString(l + `="` + escapeLabel(values[i]) + `"`)
		}
		if extraName != "" {
			if !first {
				b.WriteByte(',')
			}
			b.WriteString(extraName + `="` + extraValue + `"`)
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(formatFloat(v))
	b.WriteByte('\n')
}
