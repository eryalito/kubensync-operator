package reconciler

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
	"github.com/eryalito/kubensync-operator/internal/metrics"
)

const testConfigMap = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: {{ .Namespace.Name }}
`

func newFakeReconciler(t *testing.T) (*Reconciler, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme)
	return &Reconciler{RESTMapper: mapper, DynamicClient: dyn}, dyn
}

func failingReactor(verb string) (string, string, k8stesting.ReactionFunc) {
	return verb, "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, stderrors.New("injected")
	}
}

func TestReconcileNamespaceChangeRecordsErrorStage(t *testing.T) {
	tests := []struct {
		name  string
		spec  automationv1alpha1.ManagedResourceSpec
		fail  string
		stage string
	}{
		{
			name:  "stage-namespaces",
			spec:  automationv1alpha1.ManagedResourceSpec{NamespaceSelector: automationv1alpha1.ManagedResourceSpecNamespaceSelector{Regex: "("}},
			stage: metrics.StageNamespaces,
		},
		{
			name: "stage-data",
			spec: automationv1alpha1.ManagedResourceSpec{Template: automationv1alpha1.ManagedResourceSpecTemplate{
				Literal: testConfigMap,
				Data:    []automationv1alpha1.ManagedResourceSpecTemplateData{{Name: "d", Type: "Unsupported"}},
			}},
			stage: metrics.StageData,
		},
		{
			name:  "stage-template-parse",
			spec:  automationv1alpha1.ManagedResourceSpec{Template: automationv1alpha1.ManagedResourceSpecTemplate{Literal: "{{ .Broken"}},
			stage: metrics.StageTemplate,
		},
		{
			name:  "stage-template-execute",
			spec:  automationv1alpha1.ManagedResourceSpec{Template: automationv1alpha1.ManagedResourceSpecTemplate{Literal: `{{ template "missing" }}`}},
			stage: metrics.StageTemplate,
		},
		{
			name:  "stage-template-decode",
			spec:  automationv1alpha1.ManagedResourceSpec{Template: automationv1alpha1.ManagedResourceSpecTemplate{Literal: "a: ["}},
			stage: metrics.StageTemplate,
		},
		{
			name: "stage-mapping",
			spec: automationv1alpha1.ManagedResourceSpec{Template: automationv1alpha1.ManagedResourceSpecTemplate{
				Literal: "apiVersion: example.com/v1\nkind: Unknown\nmetadata:\n  name: x\n",
			}},
			stage: metrics.StageMapping,
		},
		{
			name:  "stage-apply",
			spec:  automationv1alpha1.ManagedResourceSpec{Template: automationv1alpha1.ManagedResourceSpecTemplate{Literal: testConfigMap}},
			fail:  "get",
			stage: metrics.StageApply,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Cleanup(func() { metrics.Forget(tt.name) })
			r, dyn := newFakeReconciler(t)
			if tt.fail != "" {
				dyn.PrependReactor(failingReactor(tt.fail))
			}
			mr := &automationv1alpha1.ManagedResource{ObjectMeta: metav1.ObjectMeta{Name: tt.name, UID: "uid"}, Spec: tt.spec}
			namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}}

			_, err := r.ReconcileNamespaceChange(context.Background(), mr, namespace)
			if err == nil {
				t.Fatal("expected an error")
			}
			if unwrapped := stderrors.Unwrap(err); unwrapped == nil || unwrapped.Error() != err.Error() {
				t.Errorf("stage tag changed the error message %q", err)
			}
			if got := testutil.ToFloat64(metrics.ReconcileErrors.WithLabelValues(tt.name, tt.stage)); got != 1 {
				t.Errorf("errors with stage %s = %v, want 1", tt.stage, got)
			}
		})
	}
}

func TestReconcileNamespaceChangeCountsDeleteFailures(t *testing.T) {
	t.Cleanup(func() { metrics.Forget("delete-failures") })
	r, dyn := newFakeReconciler(t)
	dyn.PrependReactor(failingReactor("delete"))
	stale := automationv1alpha1.CreatedResource{ApiVersion: "v1", Kind: "ConfigMap", Name: "stale", Namespace: "team", TriggerNamespace: "team"}
	mr := &automationv1alpha1.ManagedResource{
		ObjectMeta: metav1.ObjectMeta{Name: "delete-failures", UID: "uid"},
		Status:     automationv1alpha1.ManagedResourceStatus{CreatedResources: []automationv1alpha1.CreatedResource{stale}},
	}

	result, err := r.ReconcileNamespaceChange(context.Background(), mr, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Status.CreatedResources) != 1 {
		t.Errorf("resource whose delete failed is no longer tracked: %v", result.Status.CreatedResources)
	}
	if got := testutil.ToFloat64(metrics.DeleteFailures.WithLabelValues(mr.Name)); got != 1 {
		t.Errorf("delete failures = %v, want 1", got)
	}
}
