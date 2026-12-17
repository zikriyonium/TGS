package jobs

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/metrics"
)

func TestRunnerMetrics(t *testing.T) {
	r := newRunner(t, nil,
		Job{Name: "good-job", Every: time.Hour, RunAtStart: true, Run: func(context.Context) error { return nil }},
		Job{Name: "bad-job", Every: time.Hour, RunAtStart: true, Run: func(context.Context) error {
			return apperr.New(apperr.KindUnavailable, "down", "dependency down")
		}},
		Job{Name: "idle-job", Every: time.Hour, Run: func(context.Context) error { return nil }},
	)

	reg := metrics.NewRegistry()
	if err := RegisterMetrics(reg, r); err != nil {
		t.Fatal(err)
	}
	start(t, r)
	eventually(t, "both jobs to run", func() bool {
		stats := r.Stats()
		return stats["good-job"].Runs >= 1 && stats["bad-job"].Runs >= 1
	})

	out := reg.Gather()
	for _, want := range []string{
		"tgs_job_runs_total{job=\"good-job\"} 1\n",
		"tgs_job_runs_total{job=\"bad-job\"} 1\n",
		"tgs_job_runs_total{job=\"idle-job\"} 0\n",
		"tgs_job_failures_total{job=\"good-job\"} 0\n",
		"tgs_job_failures_total{job=\"bad-job\"} 1\n",
		"tgs_job_skipped_total{job=\"good-job\"} 0\n",
		"tgs_job_last_finished_timestamp_seconds{job=\"idle-job\"} 0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if ok, _ := regexp.MatchString(`tgs_job_last_finished_timestamp_seconds\{job="good-job"\} [1-9]`, out); !ok {
		t.Errorf("a job that ran must show when it finished:\n%s", out)
	}
	if !strings.Contains(out, "# TYPE tgs_job_last_duration_seconds gauge\n") {
		t.Errorf("the duration must be a gauge:\n%s", out)
	}

	if err := RegisterMetrics(reg, r); apperr.CodeOf(err) != "metrics_exists" {
		t.Errorf("registering twice: %v", err)
	}
}
