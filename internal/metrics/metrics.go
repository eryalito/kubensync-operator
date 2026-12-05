package metrics

import (
	"runtime/debug"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Stages of a reconcile an error is reported under.
const (
	// StageNamespaces covers listing namespaces and evaluating the namespace selector.
	StageNamespaces = "namespaces"
	// StageData covers fetching the data the template references.
	StageData = "data"
	// StageTemplate covers parsing, rendering and decoding the template.
	StageTemplate = "template"
	// StageMapping covers resolving the kind of a rendered resource.
	StageMapping = "mapping"
	// StageApply covers reading, creating and updating a rendered resource.
	StageApply = "apply"
	// StageStatus covers writing the ManagedResource status.
	StageStatus = "status"
	// StageOther covers errors no other stage claims.
	StageOther = "other"
)

var (
	ReconcileDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "kubensync_managedresource_reconcile_duration_seconds",
		Help: "Duration of ManagedResource reconciles across all their namespaces, by result. " +
			"Namespace events, which only reconcile the namespace that changed, are not included.",
		Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
	}, []string{"managedresource", "result"})
	ReconcileErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kubensync_managedresource_errors_total",
		Help: "Errors reconciling the ManagedResource, by stage. Counted once per failing namespace and attempt, " +
			"in reconciles of the ManagedResource and in those namespace events trigger.",
	}, []string{"managedresource", "stage"})
	DeleteFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kubensync_managedresource_delete_failures_total",
		Help: "Failed deletes of resources the ManagedResource no longer renders. " +
			"They stay tracked and are retried on the next reconcile.",
	}, []string{"managedresource"})
	DataWatches = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kubensync_data_watches",
		Help: "Objects watched because a ManagedResource references them as data with watch enabled.",
	})
)

// ObserveReconcile records a reconcile of the ManagedResource name that took duration and returned err.
func ObserveReconcile(name string, duration time.Duration, err error) {
	result := "success"
	if err != nil {
		result = "error"
	}
	ReconcileDuration.WithLabelValues(name, result).Observe(duration.Seconds())
}

// Track creates the delete failure counter of the ManagedResource name at zero, so that increase() and rate() see
// its first failure.
func Track(name string) {
	DeleteFailures.WithLabelValues(name)
}

// Forget removes the series of a deleted ManagedResource.
func Forget(name string) {
	labels := prometheus.Labels{"managedresource": name}
	ReconcileDuration.DeletePartialMatch(labels)
	ReconcileErrors.DeletePartialMatch(labels)
	DeleteFailures.DeletePartialMatch(labels)
}

// Register registers the kubensync metrics, reading ManagedResources and namespaces from reader once elected is
// closed.
func Register(registry prometheus.Registerer, reader client.Reader, elected <-chan struct{}) {
	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "kubensync_build_info",
		Help:        "Always 1, labelled with the version of the running operator.",
		ConstLabels: prometheus.Labels{"version": version()},
	})
	buildInfo.Set(1)
	registry.MustRegister(
		ReconcileDuration,
		ReconcileErrors,
		DeleteFailures,
		DataWatches,
		buildInfo,
		NewManagedResourceCollector(reader, elected),
	)
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "unknown"
	}
	return info.Main.Version
}
