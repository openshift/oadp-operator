/*
Copyright 2021.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"os"
	"reflect"
	"time"

	"github.com/go-logr/logr"
	routev1 "github.com/openshift/api/route/v1"
	security "github.com/openshift/api/security/v1"
	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	oadpclient "github.com/openshift/oadp-operator/pkg/client"
	"github.com/openshift/oadp-operator/pkg/common"
)

// DataProtectionApplicationReconciler reconciles a DataProtectionApplication object
type DataProtectionApplicationReconciler struct {
	client.Client
	Scheme            *runtime.Scheme
	Log               logr.Logger
	Context           context.Context
	NamespacedName    types.NamespacedName
	EventRecorder     record.EventRecorder
	dpa               *oadpv1alpha1.DataProtectionApplication
	ClusterWideClient client.Client
	// OperatorNamespace is the namespace the operator pod runs in. It is also
	// where the DPA namespace allowlist ConfigMap is read from.
	OperatorNamespace string
	// AllNamespaces is true when the operator is installed with a global
	// OperatorGroup (WATCH_NAMESPACE is empty, OLM's all-namespaces signal).
	AllNamespaces bool
}

var debugMode = os.Getenv("DEBUG") == "true"

//+kubebuilder:rbac:groups=oadp.openshift.io,resources=dataprotectionapplications,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=oadp.openshift.io,resources=dataprotectionapplications/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=oadp.openshift.io,resources=dataprotectionapplications/finalizers,verbs=update

//+kubebuilder:rbac:groups=config.openshift.io,resources=infrastructures,verbs=get;list;watch
//+kubebuilder:rbac:groups=cloudcredential.openshift.io,resources=credentialsrequests,verbs=get;create;update
//+kubebuilder:rbac:groups=oadp.openshift.io,resources=*,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=corev1;coordination.k8s.io,resources=secrets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=velero.io,resources=*,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=security.openshift.io,resources=securitycontextconstraints,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=security.openshift.io,resources=securitycontextconstraints,verbs=use,resourceNames=privileged
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=secrets;configmaps;pods;services;serviceaccounts;endpoints;persistentvolumeclaims;events,verbs=get;list;watch;create;update;patch;delete;deletecollection
// ReconcileVeleroRBAC (internal/controller/velero.go) creates a ClusterRole mirroring the
// velero ServiceAccount's CSV clusterPermissions, which is near-cluster-admin. RBAC
// escalation prevention rejects creating a ClusterRole that grants permissions the creator
// does not hold. The escalate verb cannot be scoped with resourceNames for the create path
// (the authorization request carries no object name on POST, see
// pkg/registry/rbac/escalation_check.go in kubernetes), so it is granted unscoped; bind,
// update and patch stay scoped to the oadp-velero ClusterRole, which is what limits what
// the operator can actually grant and modify.
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,verbs=get;list;watch;create;escalate
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,verbs=update;patch;bind,resourceNames=oadp-velero
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;update;patch
//+kubebuilder:rbac:groups=apps,resources=deployments;daemonsets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=console.openshift.io,resources=consoleclidownloads,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
//+kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete

// Reconcile is part of the main Kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *DataProtectionApplicationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.Log = log.FromContext(ctx)
	logger := r.Log.WithValues("dpa", req.NamespacedName)
	result := ctrl.Result{}
	// Set reconciler context + name
	r.Context = ctx
	r.NamespacedName = req.NamespacedName
	r.dpa = &oadpv1alpha1.DataProtectionApplication{}

	if err := r.Get(ctx, req.NamespacedName, r.dpa); err != nil {
		logger.Error(err, "unable to fetch DataProtectionApplication CR")
		return result, nil
	}
	// origDpa snapshots status before reconciliation mutates it, so the final
	// status update is a merge patch (no resourceVersion check) instead of a
	// full update, avoiding optimistic-lock conflicts when the informer cache
	// still lags behind a status write this controller (or another actor)
	// already made to the object.
	origDpa := r.dpa.DeepCopy()

	// The allowlist is evaluated here rather than by restricting the manager
	// cache: controller-runtime cache namespace scoping is static, while the
	// allowlist must be editable at runtime. The ConfigMap watch in
	// SetupWithManager re-enqueues DPAs whenever the list changes.
	allowed, denialMessage, allowlistErr := r.isDPANamespaceAllowed(ctx, req.Namespace)
	if allowlistErr != nil {
		logger.Error(allowlistErr, "unable to evaluate DataProtectionApplication namespace allowlist")
		return result, allowlistErr
	}
	if !allowed {
		if apimeta.SetStatusCondition(&r.dpa.Status.Conditions, metav1.Condition{
			Type:    oadpv1alpha1.ConditionReconciled,
			Status:  metav1.ConditionFalse,
			Reason:  oadpv1alpha1.ReconciledReasonNamespaceNotAllowed,
			Message: denialMessage,
		}) {
			if r.EventRecorder != nil {
				r.EventRecorder.Event(r.dpa, corev1.EventTypeWarning, oadpv1alpha1.ReconciledReasonNamespaceNotAllowed, denialMessage)
			}
			if err := r.Client.Status().Patch(ctx, r.dpa, client.MergeFrom(origDpa)); err != nil {
				logger.Error(err, "unable to update DataProtectionApplication status after namespace allowlist denial")
				return result, err
			}
		}
		logger.V(1).Info("skipping DataProtectionApplication reconciliation: namespace is not allowed",
			"namespace", req.Namespace, "message", denialMessage)
		return result, nil
	}

	// set client to pkg/client for use in non-reconcile functions
	oadpclient.SetClient(r.Client)

	_, err := ReconcileBatch(r.Log,
		r.ValidateDataProtectionCR,
		r.ReconcileFsRestoreHelperConfig,
		r.ReconcileBackupStorageLocations,
		r.ReconcileRegistrySecrets,
		r.ReconcileRegistries,
		r.ReconcileRegistrySVCs,
		r.ReconcileRegistryRoutes,
		r.ReconcileRegistryRouteConfigs,
		r.LabelVSLSecrets,
		r.ReconcileVolumeSnapshotLocations,
		r.ReconcileAzureWorkloadIdentitySecret,
		r.ReconcileVeleroRBAC,
		r.ReconcileVeleroDeployment,
		r.ReconcileNodeAgentConfigMap,
		r.ReconcileBackupRepositoryConfigMap,
		r.ReconcileRepositoryMaintenanceConfigMap,
		r.ReconcileNodeAgentDaemonset,
		r.ReconcileVeleroMetricsSVC,
		r.ReconcileNonAdminController,
		r.ReconcileVMFileRestoreController,
		r.ReconcileKubevirtDatamoverController,
		r.ReconcileNetworkPolicies,
	)

	if err != nil {
		apimeta.SetStatusCondition(&r.dpa.Status.Conditions,
			metav1.Condition{
				Type:    oadpv1alpha1.ConditionReconciled,
				Status:  metav1.ConditionFalse,
				Reason:  oadpv1alpha1.ReconciledReasonError,
				Message: err.Error(),
			},
		)

	} else {
		apimeta.SetStatusCondition(&r.dpa.Status.Conditions,
			metav1.Condition{
				Type:    oadpv1alpha1.ConditionReconciled,
				Status:  metav1.ConditionTrue,
				Reason:  oadpv1alpha1.ReconciledReasonComplete,
				Message: oadpv1alpha1.ReconcileCompleteMessage,
			},
		)
	}

	if dpaUsesCredentialsFile(r.dpa) {
		apimeta.SetStatusCondition(&r.dpa.Status.Conditions,
			metav1.Condition{
				Type:    oadpv1alpha1.ConditionCredentialsFileDeprecated,
				Status:  metav1.ConditionTrue,
				Reason:  "CredentialsFileDeprecated",
				Message: "config.credentialsFile is deprecated and will be removed in a future release. Please migrate to spec.credential.",
			},
		)
	} else {
		apimeta.RemoveStatusCondition(&r.dpa.Status.Conditions, oadpv1alpha1.ConditionCredentialsFileDeprecated)
	}

	// Update readiness conditions for all components
	allReady, readinessErr := r.updateReadinessConditions()
	if readinessErr != nil {
		logger.Error(readinessErr, "error updating readiness conditions")
		if err == nil {
			err = readinessErr
		}
	}

	statusErr := r.Client.Status().Patch(ctx, r.dpa, client.MergeFrom(origDpa))
	if err == nil { // Don't mask previous error
		err = statusErr
	}

	// Requeue if not all components are ready (to check again later)
	if !allReady {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, err
	}

	return ctrl.Result{}, err
}

// dpaUsesCredentialsFile reports whether any BackupLocation or SnapshotLocation in the
// DPA still configures the deprecated config.credentialsFile instead of spec.credential.
func dpaUsesCredentialsFile(dpa *oadpv1alpha1.DataProtectionApplication) bool {
	for _, bsl := range dpa.Spec.BackupLocations {
		if bsl.Velero != nil {
			if _, ok := bsl.Velero.Config["credentialsFile"]; ok {
				return true
			}
		}
	}
	for _, vsl := range dpa.Spec.SnapshotLocations {
		if vsl.Velero != nil {
			if _, ok := vsl.Velero.Config["credentialsFile"]; ok {
				return true
			}
		}
	}
	return false
}

// SetupWithManager sets up the controller with the Manager.
// SetupWithManager wires up the DPA reconciler. Note: no WithOptions(controller.Options{MaxConcurrentReconciles: ...})
// is set here, so it defaults to 1 (controller-runtime's default), meaning
// Reconcile() calls for every DPA across every namespace are fully
// serialized. The cluster-wide kubevirt-datamover singleton check in
// checkKubevirtDatamoverClusterSingleton relies on this serialization: its
// check-then-act (validate in ValidateDataProtectionCR, create later in
// ReconcileKubevirtDatamoverController) is only race-free while reconciles
// do not overlap. Raising concurrency here requires making that sequence
// atomic first (see https://github.com/openshift/oadp-operator/issues/2490 referenced on the check).
func (r *DataProtectionApplicationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	ctrlBuilder := ctrl.NewControllerManagedBy(mgr).
		For(&oadpv1alpha1.DataProtectionApplication{}, builder.WithPredicates(veleroPredicate(r.Scheme))).
		Owns(&appsv1.Deployment{}).
		Owns(&velerov1.BackupStorageLocation{}).
		Owns(&velerov1.VolumeSnapshotLocation{}).
		Owns(&appsv1.DaemonSet{}).
		Owns(&security.SecurityContextConstraints{}).
		Owns(&corev1.Service{}).
		Owns(&routev1.Route{}).
		// Owns watches ConfigMaps created by the operator (with ownerReference to DPA).
		Owns(&corev1.ConfigMap{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Watches(&corev1.Secret{}, &labelHandler{}).
		// Watches for user-created ConfigMaps referenced by DPA annotations
		// (not owned by DPA, so Owns above does not cover them).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.mapUnsupportedArgsConfigMap))

	// In AllNamespaces mode, the set of namespaces allowed to reconcile DPAs
	// can change at runtime through the allowlist ConfigMap. Re-enqueue every
	// DPA when it changes so newly allowed namespaces start reconciling and
	// removed namespaces update their status.
	if r.AllNamespaces {
		ctrlBuilder = ctrlBuilder.Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.mapDPANamespaceAllowlistConfigMap),
			builder.WithPredicates(dpaNamespaceAllowlistConfigMapPredicate(r.OperatorNamespace)),
		)
	}

	return ctrlBuilder.Complete(r)
}

// mapUnsupportedArgsConfigMap maps ConfigMap events to DPA reconcile requests
// when the ConfigMap is referenced by a DPA's unsupported server args annotation.
func (r *DataProtectionApplicationReconciler) mapUnsupportedArgsConfigMap(ctx context.Context, obj client.Object) []reconcile.Request {
	var dpas oadpv1alpha1.DataProtectionApplicationList
	if err := r.List(ctx, &dpas, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range dpas.Items {
		if dpas.Items[i].Annotations[common.UnsupportedVeleroServerArgsAnnotation] == obj.GetName() ||
			dpas.Items[i].Annotations[common.UnsupportedNodeAgentServerArgsAnnotation] == obj.GetName() {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      dpas.Items[i].Name,
					Namespace: dpas.Items[i].Namespace,
				},
			})
		}
	}
	return requests
}

type labelHandler struct{}

func (l *labelHandler) Create(ctx context.Context, evt event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	// check for the label & add it to the queue
	namespace := evt.Object.GetNamespace()
	dpaname := evt.Object.GetLabels()["dataprotectionapplication.name"]
	if evt.Object.GetLabels()[oadpv1alpha1.OadpOperatorLabel] == "" || dpaname == "" {
		return
	}

	q.Add(reconcile.Request{NamespacedName: types.NamespacedName{
		Name:      dpaname,
		Namespace: namespace,
	}})

}
func (l *labelHandler) Delete(ctx context.Context, evt event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {

	namespace := evt.Object.GetNamespace()
	dpaname := evt.Object.GetLabels()["dataprotectionapplication.name"]
	if evt.Object.GetLabels()[oadpv1alpha1.OadpOperatorLabel] == "" || dpaname == "" {
		return
	}
	q.Add(reconcile.Request{NamespacedName: types.NamespacedName{
		Name:      dpaname,
		Namespace: namespace,
	}})

}
func (l *labelHandler) Update(ctx context.Context, evt event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
	namespace := evt.ObjectNew.GetNamespace()
	dpaname := evt.ObjectNew.GetLabels()["dataprotectionapplication.name"]
	if evt.ObjectNew.GetLabels()[oadpv1alpha1.OadpOperatorLabel] == "" || dpaname == "" {
		return
	}

	// For Secrets, check if only metadata changed (e.g., ResourceVersion updates from ESO)
	// This prevents unnecessary reconciliations when external-secrets-operator updates metadata
	if oldSecret, ok := evt.ObjectOld.(*corev1.Secret); ok {
		if newSecret, ok := evt.ObjectNew.(*corev1.Secret); ok {
			// Skip reconciliation if data, stringData, and labels haven't changed
			// This filters out metadata-only updates (ResourceVersion, ManagedFields, etc.)
			if reflect.DeepEqual(oldSecret.Data, newSecret.Data) &&
				reflect.DeepEqual(oldSecret.StringData, newSecret.StringData) &&
				reflect.DeepEqual(oldSecret.Labels, newSecret.Labels) {
				return
			}
		}
	}

	q.Add(reconcile.Request{NamespacedName: types.NamespacedName{
		Name:      dpaname,
		Namespace: namespace,
	}})

}
func (l *labelHandler) Generic(ctx context.Context, evt event.TypedGenericEvent[client.Object], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {

	namespace := evt.Object.GetNamespace()
	dpaname := evt.Object.GetLabels()["dataprotectionapplication.name"]
	if evt.Object.GetLabels()[oadpv1alpha1.OadpOperatorLabel] == "" || dpaname == "" {
		return
	}
	q.Add(reconcile.Request{NamespacedName: types.NamespacedName{
		Name:      dpaname,
		Namespace: namespace,
	}})

}

type ReconcileFunc func(logr.Logger) (bool, error)

// reconcileBatch steps through a list of reconcile functions until one returns
// false or an error.
func ReconcileBatch(l logr.Logger, reconcileFuncs ...ReconcileFunc) (bool, error) {
	// TODO: #1127 DPAReconciler already have a logger, use it instead of passing to each reconcile functions
	for _, f := range reconcileFuncs {
		if cont, err := f(l); !cont || err != nil {
			return cont, err
		}
	}
	return true, nil
}
