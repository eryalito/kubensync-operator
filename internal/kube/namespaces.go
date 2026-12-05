package kube

import (
	"context"
	"regexp"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
)

func GetNamespaces(ctx context.Context, config *rest.Config) (*corev1.NamespaceList, error) {
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}

	namespaces, err := clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return namespaces, nil
}

// GetNamespacesByLabel retrieves all namespaces that match the given label selector.
func GetNamespacesByLabel(ctx context.Context, config *rest.Config, selector metav1.LabelSelector) (*corev1.NamespaceList, error) {
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}

	labelSelectorString := metav1.FormatLabelSelector(&selector)
	listOptions := metav1.ListOptions{
		LabelSelector: labelSelectorString,
	}

	return clientset.CoreV1().Namespaces().List(ctx, listOptions)
}

// NamespaceSelector selects the namespaces of a ManagedResource.
type NamespaceSelector struct {
	regex  *regexp.Regexp
	labels labels.Selector
}

func NewNamespaceSelector(managedResource *automationv1alpha1.ManagedResource) (*NamespaceSelector, error) {
	regex, err := regexp.Compile(managedResource.Spec.NamespaceSelector.Regex)
	if err != nil {
		return nil, err
	}
	labelSelector, err := metav1.LabelSelectorAsSelector(&managedResource.Spec.NamespaceSelector.LabelSelector)
	if err != nil {
		return nil, err
	}
	return &NamespaceSelector{regex: regex, labels: labelSelector}, nil
}

// Matches reports whether namespace is selected. Terminating namespaces never are.
func (s *NamespaceSelector) Matches(namespace *corev1.Namespace) bool {
	return namespace.DeletionTimestamp == nil &&
		s.regex.MatchString(namespace.Name) &&
		s.labels.Matches(labels.Set(namespace.GetLabels()))
}
