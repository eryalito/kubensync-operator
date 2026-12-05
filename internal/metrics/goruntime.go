package metrics

import (
	"os"
	"regexp"
	"runtime/debug"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

var goDebugRuntimeMetrics = regexp.MustCompile(`^/godebug/`)

// nonDefaultGODEBUG is a variable so tests do not depend on the environment and toolchain they run with.
var nonDefaultGODEBUG = func() bool {
	if os.Getenv("GODEBUG") != "" {
		return true
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "DefaultGODEBUG" && setting.Value != "" {
			return true
		}
	}
	return false
}

// TrimGoDebugMetrics replaces the Go collector controller-runtime registers with one that skips the
// /godebug/ runtime metrics, which stay at zero unless a GODEBUG setting differs from its default.
// The collector to remove must match controller-runtime's registration exactly; if it stops matching,
// the default collector is kept. It reports whether the collector was replaced.
func TrimGoDebugMetrics(registry prometheus.Registerer) bool {
	if nonDefaultGODEBUG() {
		return false
	}
	if !registry.Unregister(collectors.NewGoCollector(collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll))) {
		return false
	}
	registry.MustRegister(collectors.NewGoCollector(
		collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll),
		collectors.WithoutGoCollectorRuntimeMetrics(goDebugRuntimeMetrics),
	))
	return true
}
