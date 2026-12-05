package reconciler

import (
	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
	"github.com/eryalito/kubensync-operator/internal/kube"
	corev1 "k8s.io/api/core/v1"
)

func namespaceMatchesManagedResource(namespace *corev1.Namespace, managedResource *automationv1alpha1.ManagedResource) (bool, error) {
	if namespace.DeletionTimestamp != nil {
		return false, nil
	}
	selector, err := kube.NewNamespaceSelector(managedResource)
	if err != nil {
		return false, err
	}
	return selector.Matches(namespace), nil
}

// removeResource removes a CreatedResource from the slice if it exists.
func removeResource(resources []automationv1alpha1.CreatedResource, target automationv1alpha1.CreatedResource) []automationv1alpha1.CreatedResource {
	for i, resource := range resources {
		if resource == target {
			// Remove the element by slicing around it
			return append(resources[:i], resources[i+1:]...)
		}
	}
	return resources // Return unchanged if not found
}
