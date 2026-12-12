#!/bin/bash

set -e

echo "#############################################"
echo "#                                           #"
echo "#     Running avoidResourceUpdate Tests     #"
echo "#                                           #"
echo "#############################################"

NAMESPACE="test-kubensync-avoid-update"
MR="mr-avoid-update"
MAX_WAIT=30
INTERVAL=1

# apply_mr NAME... renders one ConfigMap per NAME
apply_mr() {
    local literal=""
    for name in "$@"; do
        literal+="      ---
      apiVersion: v1
      kind: ConfigMap
      metadata:
        name: $name
        namespace: {{ .Namespace.Name }}
      data:
        source: kubensync
"
    done
    kubectl apply -f - <<EOF
apiVersion: automation.kubensync.com/v1alpha1
kind: ManagedResource
metadata:
  name: $MR
spec:
  avoidResourceUpdate: true
  namespaceSelector:
    labelSelector:
      matchLabels:
        avoid-update: "on"
  template:
    literal: |
$literal
EOF
}

cm_exists() {
    kubectl get configmap "$1" -n $NAMESPACE > /dev/null 2>&1
}

cm_absent() {
    ! cm_exists "$1"
}

cm_source_is() {
    [ "$(kubectl get configmap "$1" -n $NAMESPACE -o jsonpath='{.data.source}' 2>/dev/null)" == "$2" ]
}

cm_owners_are() {
    [ "$(kubectl get configmap "$1" -n $NAMESPACE -o jsonpath='{.metadata.ownerReferences[*].name}')" == "$2" ]
}

tracked_are() {
    [ "$(kubectl get managedresource $MR -o jsonpath='{.status.createdResources[*].name}' | tr ' ' '\n' | sort | xargs)" == "$1" ]
}

show_state() {
    kubectl get configmap -n $NAMESPACE -o custom-columns='NAME:.metadata.name,SOURCE:.data.source,OWNERS:.metadata.ownerReferences[*].name'
    echo "Tracked: $(kubectl get managedresource $MR -o jsonpath='{.status.createdResources[*].name}')"
}

is_ready() {
    [ "$(kubectl get managedresource $MR -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null)" == "True" ]
}

# wait_until DESCRIPTION COMMAND...
wait_until() {
    local description="$1"
    shift
    for (( i=0; i<MAX_WAIT; i+=INTERVAL )); do
        if "$@"; then
            echo "$description"
            return 0
        fi
        echo "Waiting until: $description..."
        sleep $INTERVAL
    done
    echo "Timed out waiting until: $description"
    show_state
    exit 1
}

# expect DESCRIPTION COMMAND...
expect() {
    local description="$1"
    shift
    if ! "$@"; then
        echo "Failed: $description"
        show_state
        exit 1
    fi
    echo "$description"
}

kubectl create namespace $NAMESPACE
kubectl label namespace $NAMESPACE avoid-update=on
kubectl create configmap existing -n $NAMESPACE --from-literal=source=team

echo "Test: an existing resource is left untouched and not tracked"
apply_mr existing created
wait_until "ConfigMap created exists" cm_exists created
wait_until "$MR is Ready" is_ready
expect "ConfigMap existing keeps its data" cm_source_is existing team
expect "ConfigMap existing has no owner" cm_owners_are existing ""
expect "ConfigMap created is owned by $MR" cm_owners_are created $MR
expect "Only ConfigMap created is tracked" tracked_are "created"

echo "Test: a resource the ManagedResource created is not updated"
kubectl patch configmap created -n $NAMESPACE --type merge -p '{"data":{"source":"manual"}}'
apply_mr existing created extra
wait_until "ConfigMap extra was created by a new reconcile" cm_exists extra
wait_until "ConfigMap extra is tracked" tracked_are "created extra"
expect "ConfigMap created keeps the manual change" cm_source_is created manual
expect "ConfigMap existing keeps its data" cm_source_is existing team

echo "Test: when the namespace stops matching, only the resources the ManagedResource created are deleted"
kubectl label namespace $NAMESPACE avoid-update-
wait_until "Nothing is tracked" tracked_are ""
expect "ConfigMap created was deleted" cm_absent created
expect "ConfigMap extra was deleted" cm_absent extra
expect "ConfigMap existing was kept with its data" cm_source_is existing team

kubectl label namespace $NAMESPACE avoid-update=on
wait_until "ConfigMaps created and extra are tracked again" tracked_are "created extra"
expect "ConfigMap created was recreated from the template" cm_source_is created kubensync
expect "ConfigMap existing keeps its data" cm_source_is existing team

echo "Test: when the template stops rendering a resource, only the resources the ManagedResource created are deleted"
apply_mr renamed
wait_until "Only ConfigMap renamed is tracked" tracked_are "renamed"
expect "ConfigMap renamed was created" cm_exists renamed
expect "ConfigMap created was deleted" cm_absent created
expect "ConfigMap extra was deleted" cm_absent extra
expect "ConfigMap existing was kept with its data" cm_source_is existing team

echo "Test: deleting the ManagedResource deletes only the resources it created"
kubectl delete managedresource $MR
wait_until "ConfigMap renamed was garbage collected" cm_absent renamed
sleep 2
expect "ConfigMap existing was kept with its data" cm_source_is existing team

kubectl delete namespace $NAMESPACE
