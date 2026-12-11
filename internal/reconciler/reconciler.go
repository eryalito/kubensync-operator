package reconciler

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"text/template"

	automationv1alpha1 "github.com/eryalito/kubensync-operator/api/v1alpha1"
	"github.com/eryalito/kubensync-operator/internal/kube"
	"github.com/eryalito/kubensync-operator/internal/metrics"
	"github.com/go-sprout/sprout"
	"github.com/go-sprout/sprout/group/all"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
)

type Reconciler struct {
	Clientset     *kubernetes.Clientset
	DynamicClient dynamic.Interface
	RESTMapper    meta.RESTMapper
	ownerRefs     []metav1.OwnerReference
	// prepared holds the parsed template and data of the ManagedResource rendered last. Only one
	// is kept: the namespace controller renders every ManagedResource into a single namespace.
	prepared *preparedTemplate
}

type preparedTemplate struct {
	uid  types.UID
	tmpl *template.Template
	data map[string]interface{}
}

var (
	Mutex                 = sync.Mutex{}
	reconcilerLogger      = ctrl.Log.WithName("reconciler")
	reconcilerLoggerDebug = ctrl.Log.WithName("reconciler").V((1))
)

// maxTemplateDocuments bounds the documents accepted from a single rendered
// template, so a decoder that stops consuming input cannot loop indefinitely.
const maxTemplateDocuments = 1024

// nolint:gocyclo // Ignore gocyclo for this line
func (r *Reconciler) ReconcileNamespaceChange(ctx context.Context, mrDef *automationv1alpha1.ManagedResource, namespace *corev1.Namespace) (result *automationv1alpha1.ManagedResource, err error) {
	defer func() {
		if err != nil {
			metrics.ReconcileErrors.WithLabelValues(mrDef.Name, errorStage(err)).Inc()
		}
	}()
	newMRDef := mrDef.DeepCopy()
	r.ownerRefs = mrOwnerRefs(mrDef)

	matches, err := namespaceMatchesManagedResource(namespace, mrDef)
	if err != nil {
		reconcilerLogger.Error(err, "Error matching namespace with managed resource")
		return nil, withStage(metrics.StageNamespaces, err)
	}

	if !matches && !slices.ContainsFunc(mrDef.Status.CreatedResources, func(c automationv1alpha1.CreatedResource) bool {
		return c.TriggerNamespace == namespace.Name
	}) {
		return newMRDef, nil
	}

	// A namespace that no longer matches renders nothing, so the resources it triggered are deleted below.
	var objs []*unstructured.Unstructured
	if matches {
		manifests, err := r.renderTemplateForNamespace(mrDef, namespace)
		if err != nil {
			return nil, err
		}
		objs, err = decodeManifests(manifests)
		if err != nil {
			return nil, withStage(metrics.StageTemplate, err)
		}
	}

	remainingPrevCreatedResources := mrDef.Status.CreatedResources
	createdAndUpdatedResourcesList := []automationv1alpha1.CreatedResource{}

	// On any failure while applying the rendered objects, report the resources created so
	// far plus the previously tracked ones, so nothing is dropped from the status.
	defer func() {
		if err != nil {
			newMRDef.Status.CreatedResources = append(createdAndUpdatedResourcesList, remainingPrevCreatedResources...)
			result = newMRDef
		}
	}()

	for _, obj := range objs {
		ri, err := kube.GetResourceInterfaceForUnstructured(obj, r.RESTMapper, r.DynamicClient)
		if err != nil {
			return nil, withStage(metrics.StageMapping, err)
		}

		metadata, ok := obj.Object["metadata"].(map[string]interface{})
		if !ok {
			return nil, withStage(metrics.StageTemplate,
				fmt.Errorf("rendered manifest %s/%s has invalid metadata: expected a mapping", obj.GetAPIVersion(), obj.GetKind()))
		}
		metadata["ownerReferences"] = mrOwnerRefs(mrDef)
		getObj, err := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
		if err != nil {
			if !errors.IsNotFound(err) {
				return nil, withStage(metrics.StageApply, err)
			}
		}
		uid := ""
		if getObj != nil {
			uid = string(getObj.GetUID())
			metadata["ownerReferences"] = appendOwnerReference(getObj.GetOwnerReferences(), mrOwnerRefs(mrDef)[0])
		}

		if getObj == nil {
			reconcilerLoggerDebug.Info("Creating resource", "Namespace", obj.GetNamespace(), "Name", obj.GetName(), "Kind", obj.GetKind(), "ApiVersion", obj.GetAPIVersion())
			uns, err := ri.Create(ctx, obj, metav1.CreateOptions{})
			if err != nil {
				return nil, withStage(metrics.StageApply, err)
			}
			uid = string(uns.GetUID())
		} else if !mrDef.Spec.AvoidResourceUpdate {
			obj.SetResourceVersion(getObj.GetResourceVersion())
			obj.SetUID(getObj.GetUID())
			if !reflect.DeepEqual(getObj, obj) {
				reconcilerLoggerDebug.Info("Updating resource", "Namespace", obj.GetNamespace(), "Name", obj.GetName(), "Kind", obj.GetKind(), "ApiVersion", obj.GetAPIVersion())
				_, err = ri.Update(ctx, obj, metav1.UpdateOptions{})
				if err != nil {
					return nil, withStage(metrics.StageApply, err)
				}
			}
		}
		createdObject := automationv1alpha1.CreatedResource{
			ApiVersion:       obj.GetAPIVersion(),
			Kind:             obj.GetKind(),
			Name:             obj.GetName(),
			Namespace:        obj.GetNamespace(),
			UID:              uid,
			TriggerNamespace: namespace.Name,
		}
		// An existing object left untouched by avoidResourceUpdate is not ours: tracking it would get it deleted later.
		if getObj == nil || !mrDef.Spec.AvoidResourceUpdate || isOwnedBy(getObj, mrDef) {
			createdAndUpdatedResourcesList = append(createdAndUpdatedResourcesList, createdObject)
		}

		// remove created resource from the list of previously created resources, so we can delete the ones that are not needed anymore
		for i, prevResource := range remainingPrevCreatedResources {
			// If both resources are cluster-scoped
			if prevResource.Namespace == "" && createdObject.Namespace == "" && prevResource.Name == createdObject.Name && prevResource.ApiVersion == createdObject.ApiVersion && prevResource.Kind == createdObject.Kind {
				remainingPrevCreatedResources = append(remainingPrevCreatedResources[:i], remainingPrevCreatedResources[i+1:]...)
				break
			}
			// If both resources are namespace-scoped
			if prevResource.Namespace != "" && createdObject.Namespace != "" && prevResource.Name == createdObject.Name && prevResource.Namespace == createdObject.Namespace && prevResource.ApiVersion == createdObject.ApiVersion && prevResource.Kind == createdObject.Kind {
				remainingPrevCreatedResources = append(remainingPrevCreatedResources[:i], remainingPrevCreatedResources[i+1:]...)
				break
			}
		}
	}

	// Delete the remaining resources that were created in the previous reconciliation but are not needed anymore.
	for _, resource := range remainingPrevCreatedResources {
		// The trigger namespace should be the same, if not, just skip it and keep it as created
		if resource.TriggerNamespace != namespace.Name || !r.deleteTrackedResource(ctx, mrDef.Name, resource) {
			createdAndUpdatedResourcesList = append(createdAndUpdatedResourcesList, resource)
		}
	}

	newMRDef.Status.CreatedResources = createdAndUpdatedResourcesList

	reconcilerLogger.Info("End reconciling", "Namespace", namespace.Name, "ManagedResource", mrDef.Name)
	return newMRDef, nil
}

// deleteTrackedResource deletes the object of a tracked resource and reports whether it is gone. Deletes are best
// effort: any other failure is logged and the resource stays tracked, so the delete is retried on the next reconcile.
func (r *Reconciler) deleteTrackedResource(ctx context.Context, managedResource string, resource automationv1alpha1.CreatedResource) bool {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(resource.ApiVersion)
	obj.SetKind(resource.Kind)
	obj.SetName(resource.Name)
	obj.SetNamespace(resource.Namespace)
	reconcilerLoggerDebug.Info("Deleting resource", "resource", resource)
	ri, err := kube.GetResourceInterfaceForUnstructured(obj, r.RESTMapper, r.DynamicClient)
	if err == nil {
		err = ri.Delete(ctx, resource.Name, metav1.DeleteOptions{})
	}
	switch {
	case err == nil:
		return true
	case errors.IsNotFound(err) || meta.IsNoMatchError(err):
		reconcilerLoggerDebug.Info("Resource already deleted", "resource", resource)
		return true
	default:
		reconcilerLogger.Error(err, "Error deleting resource, keeping it tracked to retry on the next reconcile", "resource", resource)
		metrics.DeleteFailures.WithLabelValues(managedResource).Inc()
		return false
	}
}

// stageError tags an error with the reconcile stage it came from, without changing its message.
type stageError struct {
	stage string
	err   error
}

func (e *stageError) Error() string { return e.err.Error() }

func (e *stageError) Unwrap() error { return e.err }

func withStage(stage string, err error) error {
	return &stageError{stage: stage, err: err}
}

func errorStage(err error) string {
	var tagged *stageError
	if stderrors.As(err, &tagged) {
		return tagged.stage
	}
	return metrics.StageOther
}

// decodeManifests decodes every document of a rendered template.
func decodeManifests(manifests string) ([]*unstructured.Unstructured, error) {
	decoder := yaml.NewYAMLOrJSONDecoder(strings.NewReader(manifests), 1024)
	objs := []*unstructured.Unstructured{}
	for document := 1; ; document++ {
		if document > maxTemplateDocuments {
			return nil, fmt.Errorf("rendered template holds more than %d documents", maxTemplateDocuments)
		}
		obj := &unstructured.Unstructured{}
		err := decoder.Decode(obj)
		if err != nil {
			if stderrors.Is(err, io.EOF) {
				break
			}
			reconcilerLogger.Error(err, "Error decoding manifests", "document", document)
			return nil, fmt.Errorf("error decoding rendered manifest document %d", document)
		}
		if len(obj.Object) == 0 {
			continue
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

func mrOwnerRefs(rbacDef *automationv1alpha1.ManagedResource) []metav1.OwnerReference {
	return []metav1.OwnerReference{
		*metav1.NewControllerRef(rbacDef, schema.GroupVersionKind{
			Group:   automationv1alpha1.GroupVersion.Group,
			Version: automationv1alpha1.GroupVersion.Version,
			Kind:    "ManagedResource",
		}),
	}
}

// appendOwnerReference appends a new OwnerReference to the list of OwnerReferences if it is not already present.
// A reference with the same kind and name but another UID points to a deleted owner, such as a
// ManagedResource that was deleted and recreated, and is replaced: left in place, the garbage
// collector would delete the object.
func appendOwnerReference(list []metav1.OwnerReference, ref metav1.OwnerReference) []metav1.OwnerReference {
	for i, element := range list {
		if element.APIVersion == ref.APIVersion && element.Kind == ref.Kind && element.Name == ref.Name {
			list[i] = ref
			return list
		}
	}
	return append(list, ref)
}

func isOwnedBy(obj *unstructured.Unstructured, mr *automationv1alpha1.ManagedResource) bool {
	return slices.ContainsFunc(obj.GetOwnerReferences(), func(ref metav1.OwnerReference) bool {
		return ref.UID == mr.UID
	})
}

func (r *Reconciler) renderTemplateForNamespace(mrDef *automationv1alpha1.ManagedResource, namespace *corev1.Namespace) (string, error) {
	prepared, err := r.prepareTemplate(mrDef)
	if err != nil {
		return "", err
	}

	data := struct {
		Namespace corev1.Namespace `json:"namespace"`
		Data      map[string]interface{}
	}{
		Namespace: *namespace.DeepCopy(),
		// Template functions such as set modify maps in place, so each namespace gets its own copy.
		Data: deepCopyData(prepared.data),
	}
	var buf bytes.Buffer
	err = prepared.tmpl.Execute(&buf, data)
	if err != nil {
		return "", withStage(metrics.StageTemplate, err)
	}
	return buf.String(), nil
}

// prepareTemplate parses the template and fetches its data the first time mrDef renders in this
// Reconciler, and reuses both for the remaining namespaces.
func (r *Reconciler) prepareTemplate(mrDef *automationv1alpha1.ManagedResource) (*preparedTemplate, error) {
	if r.prepared != nil && mrDef.UID != "" && r.prepared.uid == mrDef.UID {
		return r.prepared, nil
	}

	handler := sprout.New()
	// Add all the registries to the handler
	err := handler.AddGroups(all.RegistryGroup())
	if err != nil {
		reconcilerLogger.Error(err, "Error adding registries")
		return nil, withStage(metrics.StageTemplate, err)
	}

	tmpl, err := template.New("").Funcs(handler.Build()).Parse(mrDef.Spec.Template.Literal)
	if err != nil {
		return nil, withStage(metrics.StageTemplate, err)
	}

	refdata, err := r.getTemplateData(mrDef.Spec.Template.Data)
	if err != nil {
		return nil, withStage(metrics.StageData, err)
	}

	r.prepared = &preparedTemplate{uid: mrDef.UID, tmpl: tmpl, data: refdata}
	return r.prepared, nil
}
