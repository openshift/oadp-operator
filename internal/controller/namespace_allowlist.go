package controller

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	"github.com/openshift/oadp-operator/pkg/common"
)

// isDPANamespaceAllowed reports whether the DPA controller may reconcile a
// DataProtectionApplication in namespace. It returns a human-readable reason
// when the namespace is not allowed. A non-nil error means the allowlist could
// not be evaluated and the caller should retry.
//
// In OwnNamespace mode the operator only reconciles its own namespace. In
// AllNamespaces mode the operator namespace is allowed while the allowlist
// ConfigMap does not exist; once the ConfigMap exists it is authoritative and
// the operator namespace must be listed explicitly.
//
// An empty OperatorNamespace means the reconciler was not configured (for
// example in unit tests) and the gate is skipped.
func (r *DataProtectionApplicationReconciler) isDPANamespaceAllowed(ctx context.Context, namespace string) (bool, string, error) {
	if r.OperatorNamespace == "" {
		return true, "", nil
	}

	if !r.AllNamespaces {
		if namespace == r.OperatorNamespace {
			return true, "", nil
		}
		return false, fmt.Sprintf(
			"namespace %q is not allowed to reconcile DataProtectionApplication: the operator is installed in OwnNamespace mode and only reconciles namespace %q",
			namespace, r.OperatorNamespace), nil
	}

	configMap := &corev1.ConfigMap{}
	configMapKey := types.NamespacedName{
		Namespace: r.OperatorNamespace,
		Name:      common.DPANamespaceAllowlistConfigMapName,
	}
	if err := r.Client.Get(ctx, configMapKey, configMap); err != nil {
		if apierrors.IsNotFound(err) {
			if namespace == r.OperatorNamespace {
				return true, "", nil
			}
			return false, fmt.Sprintf(
				"namespace %q is not allowed to reconcile DataProtectionApplication: ConfigMap %s/%s does not exist, so only the operator namespace %q is allowed",
				namespace, r.OperatorNamespace, common.DPANamespaceAllowlistConfigMapName, r.OperatorNamespace), nil
		}
		return false, "", fmt.Errorf("error reading DataProtectionApplication namespace allowlist ConfigMap %s/%s: %w",
			r.OperatorNamespace, common.DPANamespaceAllowlistConfigMapName, err)
	}

	raw, ok := configMap.Data[common.DPANamespaceAllowlistConfigMapKey]
	if !ok {
		return false, fmt.Sprintf(
			"namespace %q is not allowed to reconcile DataProtectionApplication: ConfigMap %s/%s does not contain key %q",
			namespace, r.OperatorNamespace, common.DPANamespaceAllowlistConfigMapName, common.DPANamespaceAllowlistConfigMapKey), nil
	}
	if _, allowed := parseNamespaceAllowlist(raw)[namespace]; allowed {
		return true, "", nil
	}
	return false, fmt.Sprintf(
		"namespace %q is not allowed to reconcile DataProtectionApplication: not listed in ConfigMap %s/%s key %q",
		namespace, r.OperatorNamespace, common.DPANamespaceAllowlistConfigMapName, common.DPANamespaceAllowlistConfigMapKey), nil
}

// parseNamespaceAllowlist splits a ConfigMap value on commas and whitespace.
// Namespace names cannot contain either character, so this accepts both the
// comma-separated and newline-separated forms.
func parseNamespaceAllowlist(raw string) map[string]struct{} {
	allowed := make(map[string]struct{})
	for _, namespace := range strings.Fields(strings.ReplaceAll(raw, ",", " ")) {
		allowed[namespace] = struct{}{}
	}
	return allowed
}

// dpaNamespaceAllowlistConfigMapPredicate limits the allowlist watch to the
// single ConfigMap the controller consumes and only reacts to updates that
// change the namespace list.
func dpaNamespaceAllowlistConfigMapPredicate(operatorNamespace string) predicate.Predicate {
	matches := func(object client.Object) bool {
		return object.GetNamespace() == operatorNamespace &&
			object.GetName() == common.DPANamespaceAllowlistConfigMapName
	}
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			return matches(e.Object)
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			return matches(e.Object)
		},
		GenericFunc: func(e event.GenericEvent) bool {
			return matches(e.Object)
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			if !matches(e.ObjectNew) {
				return false
			}
			oldConfigMap, oldOK := e.ObjectOld.(*corev1.ConfigMap)
			newConfigMap, newOK := e.ObjectNew.(*corev1.ConfigMap)
			if !oldOK || !newOK {
				return true
			}
			return oldConfigMap.Data[common.DPANamespaceAllowlistConfigMapKey] !=
				newConfigMap.Data[common.DPANamespaceAllowlistConfigMapKey]
		},
	}
}

// mapDPANamespaceAllowlistConfigMap enqueues every DPA when the allowlist
// changes. The list is shared by all DPAs, so a single update can change the
// result for any namespace. The number of DPAs is expected to be small.
func (r *DataProtectionApplicationReconciler) mapDPANamespaceAllowlistConfigMap(ctx context.Context, object client.Object) []reconcile.Request {
	if !r.AllNamespaces ||
		r.OperatorNamespace == "" ||
		object.GetNamespace() != r.OperatorNamespace ||
		object.GetName() != common.DPANamespaceAllowlistConfigMapName {
		return nil
	}

	dpaList := &oadpv1alpha1.DataProtectionApplicationList{}
	if err := r.List(ctx, dpaList); err != nil {
		log.FromContext(ctx).Error(err, "unable to list DataProtectionApplications for namespace allowlist change")
		return nil
	}

	requests := make([]reconcile.Request, 0, len(dpaList.Items))
	for i := range dpaList.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Name:      dpaList.Items[i].Name,
				Namespace: dpaList.Items[i].Namespace,
			},
		})
	}
	return requests
}
