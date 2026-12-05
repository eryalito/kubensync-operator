package controller

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
	"github.com/eryalito/kubensync-operator/internal/metrics"
)

func reconcileCount(name, result string) uint64 {
	metric := &dto.Metric{}
	Expect(metrics.ReconcileDuration.WithLabelValues(name, result).(prometheus.Metric).Write(metric)).To(Succeed())
	return metric.GetHistogram().GetSampleCount()
}

// metricSeries counts the series of collectors labelled with the ManagedResource name.
func metricSeries(name string, collectors ...prometheus.Collector) int {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors...)
	families, err := registry.Gather()
	Expect(err).NotTo(HaveOccurred())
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

var _ = Describe("ManagedResource metrics", func() {
	It("records reconciles, errors and data watches until the ManagedResource is deleted", func() {
		data := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "mr-metrics-data", Namespace: "default"}}
		Expect(k8sClient.Create(ctx, data)).To(Succeed())
		DeferCleanup(func() { Expect(k8sClient.Delete(ctx, data)).To(Succeed()) })
		r, _ := newCountingReconciler()
		mr, req := createManagedResource("mr-metrics", 2, configMapLiteral("mr-metrics", "v1"))
		DeferCleanup(metrics.Forget, mr.Name)
		Expect(k8sClient.Get(ctx, req.NamespacedName, mr)).To(Succeed())
		mr.Spec.Template.Data = []automationv1alpha1.ManagedResourceSpecTemplateData{{
			Name: "data", Type: automationv1alpha1.ConfigMap, Watch: true,
			Ref: automationv1alpha1.ManagedResourceSpecTemplateDataRef{Name: data.Name, Namespace: data.Namespace},
		}}
		Expect(k8sClient.Update(ctx, mr)).To(Succeed())
		_, err := r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(testutil.ToFloat64(metrics.DataWatches)).To(Equal(1.0))
		Expect(metricSeries(mr.Name, metrics.DeleteFailures)).To(Equal(1), "delete failures start at zero")

		By("breaking the template in both namespaces")
		Expect(k8sClient.Get(ctx, req.NamespacedName, mr)).To(Succeed())
		mr.Spec.Template.Literal = configMapLiteral("mr-metrics", "{{ .Namespace.Nope }}")
		Expect(k8sClient.Update(ctx, mr)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).To(HaveOccurred())

		Expect(reconcileCount(mr.Name, "success")).To(BeEquivalentTo(1))
		Expect(reconcileCount(mr.Name, "error")).To(BeEquivalentTo(1))
		Expect(testutil.ToFloat64(metrics.ReconcileErrors.WithLabelValues(mr.Name, metrics.StageTemplate))).To(Equal(2.0))

		By("deleting the ManagedResource")
		Expect(k8sClient.Delete(ctx, mr)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(metricSeries(mr.Name, metrics.ReconcileDuration, metrics.ReconcileErrors, metrics.DeleteFailures)).To(BeZero())
		Expect(testutil.ToFloat64(metrics.DataWatches)).To(BeZero())
	})

	It("counts a failed status write once", func() {
		base, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme.Scheme})
		Expect(err).NotTo(HaveOccurred())
		r := newReconciler(interceptor.NewClient(base, interceptor.Funcs{
			SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
				return errors.New("injected")
			},
		}))
		mr, req := createManagedResource("mr-status-failure", 1, configMapLiteral("mr-status-failure", "v1"))
		DeferCleanup(metrics.Forget, mr.Name)

		_, err = r.Reconcile(ctx, req)
		Expect(err).To(HaveOccurred())
		Expect(testutil.ToFloat64(metrics.ReconcileErrors.WithLabelValues(mr.Name, metrics.StageStatus))).To(Equal(1.0))
	})
})
