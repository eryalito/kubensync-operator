package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
	"github.com/eryalito/kubensync-operator/internal/kube"
)

const (
	statusSynced      = "synced"
	statusFailed      = "failed"
	statusUnprocessed = "unprocessed"
)

var managedResourceStatuses = []string{statusSynced, statusFailed, statusUnprocessed}

var (
	managedResourceStatusDesc = prometheus.NewDesc(
		"kubensync_managedresource_status",
		"Whether the ManagedResource is in the given status: synced, failed, "+
			"or unprocessed while its current spec has no result yet.",
		[]string{"managedresource", "status"}, nil,
	)
	managedResourceCreatedResourcesDesc = prometheus.NewDesc(
		"kubensync_managedresource_created_resources",
		"Number of resources the ManagedResource tracks as created.",
		[]string{"managedresource"}, nil,
	)
	managedResourceNamespacesDesc = prometheus.NewDesc(
		"kubensync_managedresource_namespaces",
		"Number of namespaces the ManagedResource selects. An invalid selector selects none.",
		[]string{"managedresource"}, nil,
	)
)

const listTimeout = 5 * time.Second

var log = logf.Log.WithName("metrics")

// ManagedResourceCollector reports the state of every ManagedResource at scrape time.
type ManagedResourceCollector struct {
	reader  client.Reader
	elected <-chan struct{}
}

// NewManagedResourceCollector reads ManagedResources and namespaces from reader once elected is closed.
func NewManagedResourceCollector(reader client.Reader, elected <-chan struct{}) *ManagedResourceCollector {
	return &ManagedResourceCollector{reader: reader, elected: elected}
}

func (c *ManagedResourceCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- managedResourceStatusDesc
	ch <- managedResourceCreatedResourcesDesc
	ch <- managedResourceNamespacesDesc
}

func (c *ManagedResourceCollector) Collect(ch chan<- prometheus.Metric) {
	// Replicas that are not the leader do not watch ManagedResources, and reporting them there
	// would count each one twice.
	select {
	case <-c.elected:
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	var list automationv1alpha1.ManagedResourceList
	if err := c.reader.List(ctx, &list, client.UnsafeDisableDeepCopy); err != nil {
		// An invalid metric would fail the whole scrape.
		log.Error(err, "Unable to list ManagedResources for metrics")
		return
	}
	var namespaces corev1.NamespaceList
	namespacesErr := c.reader.List(ctx, &namespaces, client.UnsafeDisableDeepCopy)
	if namespacesErr != nil {
		log.Error(namespacesErr, "Unable to list namespaces for metrics")
	}
	for i := range list.Items {
		mr := &list.Items[i]
		current := managedResourceStatus(mr)
		for _, status := range managedResourceStatuses {
			value := 0.0
			if status == current {
				value = 1
			}
			ch <- prometheus.MustNewConstMetric(managedResourceStatusDesc, prometheus.GaugeValue, value, mr.Name, status)
		}
		ch <- prometheus.MustNewConstMetric(managedResourceCreatedResourcesDesc, prometheus.GaugeValue,
			float64(len(mr.Status.CreatedResources)), mr.Name)
		if namespacesErr == nil {
			ch <- prometheus.MustNewConstMetric(managedResourceNamespacesDesc, prometheus.GaugeValue,
				float64(selectedNamespaces(mr, namespaces.Items)), mr.Name)
		}
	}
}

func selectedNamespaces(mr *automationv1alpha1.ManagedResource, namespaces []corev1.Namespace) int {
	selector, err := kube.NewNamespaceSelector(mr)
	if err != nil {
		return 0
	}
	count := 0
	for i := range namespaces {
		if selector.Matches(&namespaces[i]) {
			count++
		}
	}
	return count
}

func managedResourceStatus(mr *automationv1alpha1.ManagedResource) string {
	ready := apimeta.FindStatusCondition(mr.Status.Conditions, automationv1alpha1.ConditionReady)
	switch {
	case ready == nil || ready.ObservedGeneration < mr.Generation:
		return statusUnprocessed
	case ready.Status == metav1.ConditionTrue:
		return statusSynced
	case ready.Status == metav1.ConditionFalse:
		return statusFailed
	default:
		return statusUnprocessed
	}
}
