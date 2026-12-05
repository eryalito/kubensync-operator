package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	// Links controller-runtime's controller metrics, whose init registers the default Go collector.
	_ "sigs.k8s.io/controller-runtime/pkg/controller"
)

func setNonDefaultGODEBUG(t *testing.T, value bool) {
	t.Helper()
	original := nonDefaultGODEBUG
	nonDefaultGODEBUG = func() bool { return value }
	t.Cleanup(func() { nonDefaultGODEBUG = original })
}

func familyNames(t *testing.T, gatherer prometheus.Gatherer) map[string]bool {
	t.Helper()
	families, err := gatherer.Gather()
	if err != nil {
		t.Fatalf("gathering metrics: %v", err)
	}
	names := map[string]bool{}
	for _, family := range families {
		names[family.GetName()] = true
	}
	return names
}

func countGoDebug(names map[string]bool) int {
	count := 0
	for name := range names {
		if strings.HasPrefix(name, "go_godebug_") {
			count++
		}
	}
	return count
}

func TestTrimGoDebugMetricsReplacesControllerRuntimeCollector(t *testing.T) {
	setNonDefaultGODEBUG(t, false)
	if countGoDebug(familyNames(t, ctrlmetrics.Registry)) == 0 {
		t.Fatal("controller-runtime registry exposes no go_godebug_ metrics before trimming")
	}

	if !TrimGoDebugMetrics(ctrlmetrics.Registry) {
		t.Fatal("controller-runtime's Go collector was not replaced; its registration no longer matches")
	}
	t.Cleanup(func() {
		ctrlmetrics.Registry.Unregister(collectors.NewGoCollector(
			collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll),
			collectors.WithoutGoCollectorRuntimeMetrics(goDebugRuntimeMetrics),
		))
		ctrlmetrics.Registry.MustRegister(collectors.NewGoCollector(collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll)))
	})

	names := familyNames(t, ctrlmetrics.Registry)
	if n := countGoDebug(names); n != 0 {
		t.Errorf("%d go_godebug_ metrics still exposed after trimming", n)
	}
	for _, kept := range []string{
		"go_goroutines",
		"go_memstats_heap_inuse_bytes",
		"go_gc_duration_seconds",
		"go_cpu_classes_gc_total_cpu_seconds_total",
		"go_sched_gomaxprocs_threads",
		"process_resident_memory_bytes",
	} {
		if !names[kept] {
			t.Errorf("%s missing after trimming", kept)
		}
	}
}

func TestTrimGoDebugMetricsKeepsUnknownCollector(t *testing.T) {
	setNonDefaultGODEBUG(t, false)
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector())

	if TrimGoDebugMetrics(registry) {
		t.Fatal("replaced a Go collector that does not match controller-runtime's registration")
	}
	if !familyNames(t, registry)["go_goroutines"] {
		t.Error("original Go collector was removed")
	}
}

func TestTrimGoDebugMetricsKeepsThemWithNonDefaultGODEBUG(t *testing.T) {
	setNonDefaultGODEBUG(t, true)
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll)))

	if TrimGoDebugMetrics(registry) {
		t.Fatal("trimmed go_godebug_ metrics although GODEBUG differs from the defaults")
	}
	if countGoDebug(familyNames(t, registry)) == 0 {
		t.Error("go_godebug_ metrics were removed")
	}
}

func TestNonDefaultGODEBUGFromEnvironment(t *testing.T) {
	t.Setenv("GODEBUG", "x509sha1=1")
	if !nonDefaultGODEBUG() {
		t.Error("GODEBUG set in the environment was not detected")
	}
}
