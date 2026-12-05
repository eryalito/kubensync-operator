package metrics

import (
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func reconcileCount(t *testing.T, name, result string) uint64 {
	t.Helper()
	metric := &dto.Metric{}
	if err := ReconcileDuration.WithLabelValues(name, result).(prometheus.Metric).Write(metric); err != nil {
		t.Fatal(err)
	}
	return metric.GetHistogram().GetSampleCount()
}

func seriesOf(t *testing.T, name string, collectors ...prometheus.Collector) int {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(collectors...)
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "managedresource" && label.GetValue() == name {
					count++
				}
			}
		}
	}
	return count
}

func TestObserveReconcileLabelsResult(t *testing.T) {
	t.Cleanup(func() { Forget("observed") })
	ObserveReconcile("observed", time.Second, nil)
	ObserveReconcile("observed", time.Second, nil)
	ObserveReconcile("observed", time.Second, errors.New("failed"))

	if got := reconcileCount(t, "observed", "success"); got != 2 {
		t.Errorf("successful reconciles = %d, want 2", got)
	}
	if got := reconcileCount(t, "observed", "error"); got != 1 {
		t.Errorf("failed reconciles = %d, want 1", got)
	}
}

func TestForgetRemovesTheSeriesOfOneManagedResource(t *testing.T) {
	t.Cleanup(func() { Forget("kept") })
	for _, name := range []string{"deleted", "kept"} {
		ObserveReconcile(name, time.Second, nil)
		ReconcileErrors.WithLabelValues(name, StageApply).Inc()
		DeleteFailures.WithLabelValues(name).Inc()
	}

	Forget("deleted")

	if n := seriesOf(t, "deleted", ReconcileDuration, ReconcileErrors, DeleteFailures); n != 0 {
		t.Errorf("%d series left for the deleted ManagedResource", n)
	}
	if n := seriesOf(t, "kept", ReconcileDuration, ReconcileErrors, DeleteFailures); n != 3 {
		t.Errorf("%d series left for the other ManagedResource, want 3", n)
	}
}

func TestTrackStartsDeleteFailuresAtZero(t *testing.T) {
	t.Cleanup(func() { Forget("tracked") })
	Track("tracked")

	if n := seriesOf(t, "tracked", DeleteFailures); n != 1 {
		t.Fatalf("%d delete failure series after tracking, want 1", n)
	}
	if got := testutil.ToFloat64(DeleteFailures.WithLabelValues("tracked")); got != 0 {
		t.Errorf("delete failures = %v, want 0", got)
	}
}

func TestRegisterExposesLintFreeMetrics(t *testing.T) {
	registry := prometheus.NewPedanticRegistry()
	Register(registry, newFakeClient(t, interceptor.Funcs{}), elected())
	t.Cleanup(func() { Forget("lint") })
	ObserveReconcile("lint", time.Second, nil)
	ReconcileErrors.WithLabelValues("lint", StageApply).Inc()
	DeleteFailures.WithLabelValues("lint").Inc()

	problems, err := testutil.GatherAndLint(registry)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Errorf("%s: %s", problem.Metric, problem.Text)
	}
	if n, err := testutil.GatherAndCount(registry, "kubensync_build_info"); err != nil || n != 1 {
		t.Errorf("kubensync_build_info series = %d, error %v", n, err)
	}
}
