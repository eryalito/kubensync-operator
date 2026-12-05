package metrics

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
)

func managedResource(name string, generation int64, created int, ready *metav1.Condition) *automationv1alpha1.ManagedResource {
	mr := &automationv1alpha1.ManagedResource{
		ObjectMeta: metav1.ObjectMeta{Name: name, Generation: generation},
	}
	for range created {
		mr.Status.CreatedResources = append(mr.Status.CreatedResources, automationv1alpha1.CreatedResource{})
	}
	if ready != nil {
		ready.Type = automationv1alpha1.ConditionReady
		mr.Status.Conditions = []metav1.Condition{*ready}
	}
	return mr
}

func newFakeClient(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := automationv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

func namespace(name string, labels map[string]string, terminating bool) *corev1.Namespace {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	if terminating {
		now := metav1.Now()
		ns.DeletionTimestamp = &now
		ns.Finalizers = []string{"kubernetes"}
	}
	return ns
}

func elected() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func TestManagedResourceCollectorReportsStatus(t *testing.T) {
	reader := newFakeClient(t, interceptor.Funcs{},
		managedResource("synced", 2, 3, &metav1.Condition{Status: metav1.ConditionTrue, ObservedGeneration: 2}),
		managedResource("failed", 1, 1, &metav1.Condition{Status: metav1.ConditionFalse, ObservedGeneration: 1}),
		managedResource("new", 1, 0, nil),
		managedResource("edited", 3, 2, &metav1.Condition{Status: metav1.ConditionTrue, ObservedGeneration: 2}),
		managedResource("unknown", 1, 0, &metav1.Condition{Status: metav1.ConditionUnknown, ObservedGeneration: 1}),
	)

	expected := `
# HELP kubensync_managedresource_created_resources Number of resources the ManagedResource tracks as created.
# TYPE kubensync_managedresource_created_resources gauge
kubensync_managedresource_created_resources{managedresource="edited"} 2
kubensync_managedresource_created_resources{managedresource="failed"} 1
kubensync_managedresource_created_resources{managedresource="new"} 0
kubensync_managedresource_created_resources{managedresource="synced"} 3
kubensync_managedresource_created_resources{managedresource="unknown"} 0
# HELP kubensync_managedresource_status Whether the ManagedResource is in the given status: synced, failed, or unprocessed while its current spec has no result yet.
# TYPE kubensync_managedresource_status gauge
kubensync_managedresource_status{managedresource="edited",status="failed"} 0
kubensync_managedresource_status{managedresource="edited",status="synced"} 0
kubensync_managedresource_status{managedresource="edited",status="unprocessed"} 1
kubensync_managedresource_status{managedresource="failed",status="failed"} 1
kubensync_managedresource_status{managedresource="failed",status="synced"} 0
kubensync_managedresource_status{managedresource="failed",status="unprocessed"} 0
kubensync_managedresource_status{managedresource="new",status="failed"} 0
kubensync_managedresource_status{managedresource="new",status="synced"} 0
kubensync_managedresource_status{managedresource="new",status="unprocessed"} 1
kubensync_managedresource_status{managedresource="synced",status="failed"} 0
kubensync_managedresource_status{managedresource="synced",status="synced"} 1
kubensync_managedresource_status{managedresource="synced",status="unprocessed"} 0
kubensync_managedresource_status{managedresource="unknown",status="failed"} 0
kubensync_managedresource_status{managedresource="unknown",status="synced"} 0
kubensync_managedresource_status{managedresource="unknown",status="unprocessed"} 1
`
	collector := NewManagedResourceCollector(reader, elected())
	if err := testutil.CollectAndCompare(collector, strings.NewReader(expected),
		"kubensync_managedresource_created_resources", "kubensync_managedresource_status"); err != nil {
		t.Error(err)
	}
	if problems, err := testutil.CollectAndLint(collector); err != nil || len(problems) > 0 {
		t.Errorf("lint problems %v, error %v", problems, err)
	}
}

func TestManagedResourceCollectorReportsNothingUntilElected(t *testing.T) {
	reader := newFakeClient(t, interceptor.Funcs{}, managedResource("synced", 1, 0, nil))

	if n := testutil.CollectAndCount(NewManagedResourceCollector(reader, make(chan struct{}))); n != 0 {
		t.Errorf("reported %d metrics before being elected", n)
	}
}

func TestManagedResourceCollectorReportsNothingWhenListFails(t *testing.T) {
	reader := newFakeClient(t, interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("cache not synced")
		},
	}, managedResource("synced", 1, 0, nil))

	if n := testutil.CollectAndCount(NewManagedResourceCollector(reader, elected())); n != 0 {
		t.Errorf("reported %d metrics although listing failed", n)
	}
}

func withSelector(mr *automationv1alpha1.ManagedResource, regex string, labels map[string]string) *automationv1alpha1.ManagedResource {
	mr.Spec.NamespaceSelector.Regex = regex
	mr.Spec.NamespaceSelector.LabelSelector.MatchLabels = labels
	return mr
}

func TestManagedResourceCollectorReportsSelectedNamespaces(t *testing.T) {
	prod := map[string]string{"env": "prod"}
	objects := []client.Object{
		withSelector(managedResource("all", 1, 0, nil), "", nil),
		withSelector(managedResource("teams", 1, 0, nil), "^team-", nil),
		withSelector(managedResource("prod", 1, 0, nil), "", prod),
		withSelector(managedResource("invalid", 1, 0, nil), "(", nil),
		namespace("team-a", nil, false),
		namespace("team-b", prod, false),
		namespace("other", prod, false),
		namespace("team-c", nil, true),
	}

	expected := `
# HELP kubensync_managedresource_namespaces Number of namespaces the ManagedResource selects. An invalid selector selects none.
# TYPE kubensync_managedresource_namespaces gauge
kubensync_managedresource_namespaces{managedresource="all"} 3
kubensync_managedresource_namespaces{managedresource="invalid"} 0
kubensync_managedresource_namespaces{managedresource="prod"} 2
kubensync_managedresource_namespaces{managedresource="teams"} 2
`
	collector := NewManagedResourceCollector(newFakeClient(t, interceptor.Funcs{}, objects...), elected())
	if err := testutil.CollectAndCompare(collector, strings.NewReader(expected), "kubensync_managedresource_namespaces"); err != nil {
		t.Error(err)
	}
}

func TestManagedResourceCollectorSkipsNamespacesWhenListingThemFails(t *testing.T) {
	reader := newFakeClient(t, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.NamespaceList); ok {
				return errors.New("cache not synced")
			}
			return c.List(ctx, list, opts...)
		},
	}, managedResource("synced", 1, 0, nil))

	collector := NewManagedResourceCollector(reader, elected())
	if n := testutil.CollectAndCount(collector, "kubensync_managedresource_namespaces"); n != 0 {
		t.Errorf("reported %d namespace counts although listing namespaces failed", n)
	}
	if n := testutil.CollectAndCount(collector, "kubensync_managedresource_status"); n != 3 {
		t.Errorf("reported %d status series, want 3", n)
	}
}
