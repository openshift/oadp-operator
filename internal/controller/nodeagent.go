package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"

	"github.com/go-logr/logr"
	configv1 "github.com/openshift/api/config/v1"
	"github.com/operator-framework/operator-lib/proxy"
	"github.com/velero-io/velero/pkg/install"
	"github.com/velero-io/velero/pkg/util/kube"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	"github.com/openshift/oadp-operator/pkg/common"
	"github.com/openshift/oadp-operator/pkg/credentials"
	"github.com/openshift/oadp-operator/pkg/credentials/stsflow"
)

const (
	FsRestoreHelperCM       = "fs-restore-action-config"
	HostPods                = "host-pods"
	HostPlugins             = "host-plugins"
	Cluster                 = "cluster"
	IBMCloudPlatform        = "IBMCloud"
	GenericPVHostPath       = "/var/lib/kubelet/pods"
	IBMCloudPVHostPath      = "/var/data/kubelet/pods"
	GenericPluginsHostPath  = "/var/lib/kubelet/plugins"
	IBMCloudPluginsHostPath = "/var/data/kubelet/plugins"
	FSPVHostPathEnvVar      = "FS_PV_HOSTPATH"
	PluginsHostPathEnvVar   = "PLUGINS_HOSTPATH"
	NodeAgentCMVersionLabel = "openshift.io/node-agent-cm-version"
)

var (
	// v1.MountPropagationHostToContainer is a const. Const cannot be pointed to.
	// we need to declare mountPropagationToHostContainer so that we have an address to point to
	// for ds.Spec.Template.Spec.Volumes[].Containers[].VolumeMounts[].MountPropagation
	mountPropagationToHostContainer = corev1.MountPropagationHostToContainer
	nodeAgentMatchLabels            = map[string]string{
		"component": common.Velero,
		"name":      common.NodeAgent,
	}
	nodeAgentLabelSelector = &metav1.LabelSelector{
		MatchLabels: nodeAgentMatchLabels,
	}
)

// NodeAgentConfigMapWithPrivileged is needed because the node agent ConfigMap needs to set
// PrivilegedFsBackup to true if we're enabling fs-backup, but there isn't a separate Privileged
// DPA spec field, as this must always be privileged in OpenShift
type nodeAgentConfigMapWithPrivileged struct {
	oadpv1alpha1.NodeAgentConfigMapSettings `json:",inline"`
	PrivilegedFsBackup                      bool   `json:"privilegedFsBackup,omitempty"`
	PriorityClassName                       string `json:"priorityClassName,omitempty"`
}

// getFsPvHostPath returns the host path for persistent volumes based on the platform type.
func getFsPvHostPath(platformType string) string {
	// Check if environment variables are set for host paths
	if envFs := os.Getenv(FSPVHostPathEnvVar); envFs != "" {
		return envFs
	}

	// Return platform-specific host paths
	switch platformType {
	case IBMCloudPlatform:
		return IBMCloudPVHostPath
	default:
		return GenericPVHostPath
	}
}

// getPluginsHostPath returns the host path for persistent volumes based on the platform type.
func getPluginsHostPath(platformType string) string {
	// Check if environment var is set for host plugins
	if env := os.Getenv(PluginsHostPathEnvVar); env != "" {
		return env
	}

	// Return platform-specific host paths
	switch platformType {
	case IBMCloudPlatform:
		return IBMCloudPluginsHostPath
	default:
		return GenericPluginsHostPath
	}
}

func getNodeAgentObjectMeta(r *DataProtectionApplicationReconciler) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:      common.NodeAgent,
		Namespace: r.NamespacedName.Namespace,
		Labels:    nodeAgentMatchLabels,
	}
}

// isNodeAgentEnabled checks if the NodeAgent is enabled.
func isNodeAgentEnabled(dpa *oadpv1alpha1.DataProtectionApplication) bool {
	if dpa.Spec.Configuration.NodeAgent != nil && dpa.Spec.Configuration.NodeAgent.Enable != nil && *dpa.Spec.Configuration.NodeAgent.Enable {
		return true
	}

	return false
}

// isNodeAgentCMRequired checks if at least one required field is present in NodeAgentConfigMapSettings or PodConfig.
// The NodeAgent ConfigMap is now always required whenever node-agent is enabled, so that
// OADP can consistently label Velero's dynamically-spawned data-mover pods (CSI
// DataUpload/DataDownload, PodVolumeBackup/Restore) for NetworkPolicy coverage - see
// networkPolicyMoverLabel in networkpolicy.go. The config/disableFsBackup parameters are
// unused now but kept for API stability/clarity at call sites.
func isNodeAgentCMRequired(config oadpv1alpha1.NodeAgentConfigMapSettings, disableFsBackup *bool) bool {
	return true
}

// getDefaultStorageClass returns the name of the cluster's default StorageClass, if one exists.
// A StorageClass is considered default if it has the annotation
// "storageclass.kubernetes.io/is-default-class" set to "true".
func (r *DataProtectionApplicationReconciler) getDefaultStorageClass() (string, error) {
	scList := &storagev1.StorageClassList{}
	if err := r.Client.List(r.Context, scList); err != nil {
		return "", fmt.Errorf("failed to list storage classes: %w", err)
	}
	for i := range scList.Items {
		sc := &scList.Items[i]
		if sc.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" {
			return sc.Name, nil
		}
	}
	return "", nil
}

// updateNodeAgentCM handles the creation or update of the NodeAgent ConfigMap with all required data.
func (r *DataProtectionApplicationReconciler) updateNodeAgentCM(cm *corev1.ConfigMap) error {
	// Set the owner reference to ensure the ConfigMap is managed by the DPA
	if err := controllerutil.SetControllerReference(r.dpa, cm, r.Scheme); err != nil {
		return fmt.Errorf("failed to set controller reference: %w", err)
	}

	// determine PrivilegedFsBackup from DisableFsBackup setting
	privilegedFsBackup := r.dpa.Spec.Configuration.Velero.DisableFsBackup == nil ||
		!*r.dpa.Spec.Configuration.Velero.DisableFsBackup

	configWithPrivileged := nodeAgentConfigMapWithPrivileged{
		NodeAgentConfigMapSettings: r.dpa.Spec.Configuration.NodeAgent.NodeAgentConfigMapSettings,
		PrivilegedFsBackup:         privilegedFsBackup,
	}

	// Propagate PriorityClassName from PodConfig so Velero's node-agent server can apply it
	// to data mover pods it launches at runtime (read from the ConfigMap, not the DaemonSet spec).
	if r.dpa.Spec.Configuration.NodeAgent.PodConfig != nil {
		configWithPrivileged.PriorityClassName = r.dpa.Spec.Configuration.NodeAgent.PodConfig.PriorityClassName
	}

	// Always ensure Velero's dynamically-spawned data-mover pods (CSI DataUpload/DataDownload,
	// PodVolumeBackup/Restore) carry networkPolicyMoverLabel, so reconcileVeleroMoverNetworkPolicy
	// can select them. Copy the map first to avoid mutating the DPA spec, and merge on top of
	// (rather than overwrite) any user-supplied PodLabels; our label always wins on key conflict
	// so NetworkPolicy coverage cannot be silently disabled via user config.
	mergedPodLabels := make(map[string]string, len(configWithPrivileged.PodLabels)+1)
	for k, v := range configWithPrivileged.PodLabels {
		mergedPodLabels[k] = v
	}
	mergedPodLabels[networkPolicyMoverLabel] = networkPolicyMoverLabelValue
	configWithPrivileged.PodLabels = mergedPodLabels

	// If CachePVCConfig is set but StorageClass is empty, resolve the cluster's default StorageClass.
	// This prevents restore failures when local storage is limited by ensuring a StorageClass is available
	// for cache PVC provisioning, even when the user doesn't explicitly specify one.
	if configWithPrivileged.CachePVCConfig != nil && configWithPrivileged.CachePVCConfig.StorageClass == "" {
		defaultSC, err := r.getDefaultStorageClass()
		if err != nil {
			r.Log.Info("Failed to resolve default StorageClass for cache PVC, cache volume will be disabled", "error", err)
			configWithPrivileged.CachePVCConfig = nil
		} else if defaultSC != "" {
			// Create a copy to avoid modifying the DPA spec
			cachePVCCopy := *configWithPrivileged.CachePVCConfig
			cachePVCCopy.StorageClass = defaultSC
			configWithPrivileged.CachePVCConfig = &cachePVCCopy
			r.Log.Info("Resolved default StorageClass for cache PVC", "storageClass", defaultSC)
		} else {
			r.Log.Info("No default StorageClass found, cache volume will be disabled unless a StorageClass is specified in cachePVC config")
			configWithPrivileged.CachePVCConfig = nil
		}
	}

	// If PodResources is set all fields must be filled for the Velero parser or it will be rejected.
	// Fill unused fields with "0" as "" will cause parser rejection.
	configWithPrivileged.PodResources = newPodResourcesWithUnboundedDefaults(configWithPrivileged.PodResources)

	// Convert NodeAgentConfigMapSettings to a generic map
	configNodeAgentJSON, err := json.Marshal(configWithPrivileged)
	if err != nil {
		return fmt.Errorf("failed to serialize node agent config: %w", err)
	}

	cm.Name = common.NodeAgentConfigMapPrefix + r.dpa.Name
	cm.Namespace = r.NamespacedName.Namespace
	cm.Labels = map[string]string{
		"app.kubernetes.io/instance":   r.dpa.Name,
		"app.kubernetes.io/managed-by": common.OADPOperator,
		"app.kubernetes.io/component":  "node-agent-config",
		oadpv1alpha1.OadpOperatorLabel: "True",
	}

	// Apply user-provided resource labels and annotations
	cm.Labels, cm.Annotations = applyResourceLabels(r.dpa, cm.Labels, cm.Annotations)
	cm.Annotations = applyResourceAnnotations(r.dpa, cm.Annotations)

	if cm.Data == nil {
		cm.Data = make(map[string]string)
	}
	cm.Data["node-agent-config"] = string(configNodeAgentJSON)

	return nil
}

// ReconcileNodeAgentConfigMap handles creation, update, and deletion of the NodeAgent ConfigMap.
func (r *DataProtectionApplicationReconciler) ReconcileNodeAgentConfigMap(log logr.Logger) (bool, error) {
	dpa := r.dpa
	cmName := types.NamespacedName{Name: common.NodeAgentConfigMapPrefix + dpa.Name, Namespace: r.NamespacedName.Namespace}
	configMap := corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName.Name,
			Namespace: cmName.Namespace,
		},
	}

	if !isNodeAgentEnabled(dpa) || !isNodeAgentCMRequired(dpa.Spec.Configuration.NodeAgent.NodeAgentConfigMapSettings, dpa.Spec.Configuration.Velero.DisableFsBackup) {
		err := r.Get(r.Context, cmName, &configMap)
		if err != nil && !errors.IsNotFound(err) {
			return false, err
		}
		if errors.IsNotFound(err) {
			return true, nil
		}
		deleteContext := context.Background()
		if err := r.Delete(deleteContext, &configMap); err != nil {
			if errors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
		r.EventRecorder.Event(&configMap, corev1.EventTypeNormal, "DeletedNodeAgentConfigMap", "NodeAgent config map deleted")
		return true, nil
	}

	op, err := controllerutil.CreateOrPatch(r.Context, r.Client, &configMap, func() error {
		return r.updateNodeAgentCM(&configMap)
	})
	if err != nil {
		return false, fmt.Errorf("failed to create or patch config map: %w", err)
	}

	if op == controllerutil.OperationResultCreated {
		r.EventRecorder.Event(&configMap, corev1.EventTypeNormal, "CreatedNodeAgentConfigMap", "NodeAgent config map created")
	} else if op == controllerutil.OperationResultUpdated {
		r.EventRecorder.Event(&configMap, corev1.EventTypeNormal, "UpdatedNodeAgentConfigMap", "NodeAgent config map updated")
	}

	return true, nil
}

func (r *DataProtectionApplicationReconciler) ReconcileNodeAgentDaemonset(log logr.Logger) (bool, error) {
	dpa := r.dpa
	// Define "static" portion of daemonset
	ds := &appsv1.DaemonSet{
		ObjectMeta: getNodeAgentObjectMeta(r),
	}

	if !isNodeAgentEnabled(dpa) {
		deleteContext := context.Background()
		if err := r.Get(deleteContext, types.NamespacedName{
			Name:      ds.Name,
			Namespace: r.NamespacedName.Namespace,
		}, ds); err != nil {
			if errors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
		// no errors means there is already an existing DaemonSet.
		// TODO: Check if NodeAgent is in use, a backup is running, so don't blindly delete NodeAgent.
		if err := r.Delete(deleteContext, ds, &client.DeleteOptions{PropagationPolicy: ptr.To(metav1.DeletePropagationForeground)}); err != nil {
			if errors.IsNotFound(err) {
				return true, nil
			}
			// TODO: Come back and fix event recording to be consistent
			r.EventRecorder.Event(ds, corev1.EventTypeNormal, "DeleteDaemonSetFailed", "Got DaemonSet to delete but could not delete err:"+err.Error())
			return false, err
		}
		r.EventRecorder.Event(ds, corev1.EventTypeNormal, "DeletedDaemonSet", "DaemonSet deleted")

		return true, nil
	}

	op, err := controllerutil.CreateOrPatch(r.Context, r.Client, ds, func() error {
		// Deployment selector is immutable so we set this value only if
		// a new object is going to be created
		if ds.ObjectMeta.CreationTimestamp.IsZero() {
			if ds.Spec.Selector == nil {
				ds.Spec.Selector = &metav1.LabelSelector{}
			}
			var err error
			if ds.Spec.Selector == nil {
				ds.Spec.Selector = &metav1.LabelSelector{
					MatchLabels: make(map[string]string),
				}
			}
			if ds.Spec.Selector.MatchLabels == nil {
				ds.Spec.Selector.MatchLabels = make(map[string]string)
			}
			ds.Spec.Selector.MatchLabels, err = common.AppendUniqueKeyTOfTMaps(ds.Spec.Selector.MatchLabels, nodeAgentLabelSelector.MatchLabels)
			if err != nil {
				return fmt.Errorf("failed to append labels to selector: %s", err)
			}
		}

		if _, err := r.buildNodeAgentDaemonset(ds); err != nil {
			return err
		}
		if err := controllerutil.SetControllerReference(dpa, ds, r.Scheme); err != nil {
			return err
		}
		if dpa.Spec.Configuration.NodeAgent.NodeAgentConfigMapSettings.LoadAffinityConfig != nil {
			var terms []corev1.NodeSelectorTerm
			for _, aff := range dpa.Spec.Configuration.NodeAgent.NodeAgentConfigMapSettings.LoadAffinityConfig {
				la := &kube.LoadAffinity{
					NodeSelector: aff.NodeSelector,
					StorageClass: aff.StorageClass,
				}
				if a := kube.ToSystemAffinity(la, nil); a != nil {
					terms = append(terms, a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms...)
				}
			}
			common.SortNodeSelectorTerms(terms)
			if len(terms) > 0 {
				ds.Spec.Template.Spec.Affinity = &corev1.Affinity{
					NodeAffinity: &corev1.NodeAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
							NodeSelectorTerms: terms,
						},
					},
				}
			}
		}
		return nil
	})

	if err != nil {
		if errors.IsInvalid(err) {
			cause, isStatusCause := errors.StatusCause(err, metav1.CauseTypeFieldValueInvalid)
			if isStatusCause && cause.Field == "spec.selector" {
				// recreate deployment
				// TODO: check for in-progress backup/restore to wait for it to finish
				log.Info("Found immutable selector from previous daemonset, recreating NodeAgent daemonset")
				err := r.Delete(r.Context, ds)
				if err != nil {
					return false, err
				}
				return r.ReconcileNodeAgentDaemonset(log)
			}
		}
		return false, err
	}

	if op == controllerutil.OperationResultCreated || op == controllerutil.OperationResultUpdated {
		// Trigger event to indicate NodeAgent was created or updated
		r.EventRecorder.Event(ds,
			corev1.EventTypeNormal,
			"NodeAgentDaemonsetReconciled",
			fmt.Sprintf("performed %s on NodeAgent deployment %s/%s", op, ds.Namespace, ds.Name),
		)
	}

	return true, nil
}

/**
 * This function builds NodeAgent Daemonset. It calls /pkg/credentials function AppendCloudProviderVolumes
 * args: velero - the velero object pointer
 * 		 ds		- pointer to daemonset with objectMeta defined
 * returns: (pointer to daemonset, nil) if successful
 */
func (r *DataProtectionApplicationReconciler) buildNodeAgentDaemonset(ds *appsv1.DaemonSet) (*appsv1.DaemonSet, error) {
	dpa := r.dpa

	if ds == nil {
		return nil, fmt.Errorf("DaemonSet cannot be nil")
	}

	var nodeAgentResourceReqs corev1.ResourceRequirements
	var nodeAgentAnnotations map[string]string
	if dpa.Spec.Configuration != nil && dpa.Spec.Configuration.NodeAgent != nil && dpa.Spec.Configuration.NodeAgent.PodConfig != nil {
		nodeAgentAnnotations = dpa.Spec.Configuration.NodeAgent.PodConfig.Annotations
	}

	// get resource requirements for nodeAgent ds
	// ignoring err here as it is checked in validator.go
	nodeAgentResourceReqs, _ = getNodeAgentResourceReqs(dpa)
	// Update Items in ObjectMeta
	dsName := ds.Name

	// Check if NodeAgent ConfigMap exists, if it does not
	// we will pass empty string to the install.DaemonSet function
	cmName := types.NamespacedName{Name: common.NodeAgentConfigMapPrefix + dpa.Name, Namespace: ds.Namespace}
	var configMapName string
	var configMapGeneration string
	var configMap corev1.ConfigMap

	if err := r.Get(r.Context, cmName, &configMap); err != nil {
		if !errors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to check NodeAgent ConfigMap: %w", err)
		}
	} else {
		configMapName = cmName.Name
		configMapGeneration = configMap.ResourceVersion
	}

	// Determine the backup-repository-configmap name to pass to the node-agent DaemonSet
	// so it can read Kopia repository settings (e.g. cacheLimitMB) needed for cache volume
	// size calculations during restore operations.
	var backupRepoConfigMapName string
	if isBackupRepositoryCmRequired(dpa.Spec.Configuration.NodeAgent) {
		backupRepoCmName := r.GetBackupRepositoryConfigMapName()
		backupRepoConfigMapName = backupRepoCmName.Name
	}

	installDs := install.DaemonSet(ds.Namespace,
		install.WithResources(nodeAgentResourceReqs),
		install.WithImage(getVeleroImage(dpa)),
		install.WithAnnotations(nodeAgentAnnotations),
		install.WithSecret(false),
		install.WithServiceAccountName(common.Velero),
		install.WithNodeAgentConfigMap(configMapName),
		install.WithLabels(map[string]string{NodeAgentCMVersionLabel: configMapGeneration}),
		install.WithBackupRepoConfigMap(backupRepoConfigMapName),
		install.WithPriorityClassName(func() string {
			if dpa.Spec.Configuration.NodeAgent != nil && dpa.Spec.Configuration.NodeAgent.PodConfig != nil {
				return dpa.Spec.Configuration.NodeAgent.PodConfig.PriorityClassName
			}
			return ""
		}()),
	)
	ds.TypeMeta = installDs.TypeMeta
	var err error
	ds.Labels, err = common.AppendUniqueKeyTOfTMaps(ds.Labels, installDs.Labels)
	if err != nil {
		return nil, fmt.Errorf("NodeAgent daemonset label: %s", err)
	}
	// Update Spec
	ds.Spec = installDs.Spec
	ds.Name = dsName

	return r.customizeNodeAgentDaemonset(ds)
}

func (r *DataProtectionApplicationReconciler) customizeNodeAgentDaemonset(ds *appsv1.DaemonSet) (*appsv1.DaemonSet, error) {
	dpa := r.dpa

	// customize specs
	ds.Spec.Selector = nodeAgentLabelSelector
	ds.Spec.UpdateStrategy = appsv1.DaemonSetUpdateStrategy{
		Type: appsv1.RollingUpdateDaemonSetStrategyType,
	}

	ds.Spec.Template.Spec.Volumes = append(ds.Spec.Template.Spec.Volumes,
		// append certs volume
		corev1.Volume{
			Name: "certs",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		// append home-velero volume
		corev1.Volume{
			Name: "home-velero",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		// append credentials volume
		corev1.Volume{
			Name: "credentials",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		// append /tmp volume
		corev1.Volume{
			Name: "tmp",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		// used for short-lived credentials, inert if not used
		corev1.Volume{
			Name: "bound-sa-token",
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{
						{
							ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
								Audience:          "openshift",
								ExpirationSeconds: ptr.To(int64(3600)),
								Path:              "token",
							},
						},
					},
				},
			},
		},
	)

	privileged := true

	if dpa.Spec.Configuration.Velero.DisableFsBackup != nil {
		privileged = !*dpa.Spec.Configuration.Velero.DisableFsBackup
	}

	ds.Spec.Template.Spec.SecurityContext = &corev1.PodSecurityContext{
		RunAsNonRoot: ptr.To(!privileged),
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
		SupplementalGroups: dpa.Spec.Configuration.NodeAgent.SupplementalGroups,
	}

	if privileged {
		ds.Spec.Template.Spec.SecurityContext.RunAsUser = ptr.To(int64(0))
		// Privileged containers always run as Unconfined seccomp profile
		// Changing to match the default behavior of the privileged node-agent
		ds.Spec.Template.Spec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeUnconfined,
		}
	}

	// check platform type
	platformType, err := r.getPlatformType()
	if err != nil {
		return nil, fmt.Errorf("error checking platform type: %s", err)
	}

	// Remove HostPods and HostPlugins volumes if not running in privileged mode.
	// Note: This code may be removed in the future once the following upstream issue is resolved:
	// https://github.com/velero-io/velero/issues/8185
	var updatedVolumes []corev1.Volume
	for _, vol := range ds.Spec.Template.Spec.Volumes {
		if privileged {
			if vol.HostPath != nil {
				switch vol.Name {
				case HostPods:
					vol.HostPath.Path = getFsPvHostPath(platformType)
				case HostPlugins:
					vol.HostPath.Path = getPluginsHostPath(platformType)
				}
			}
			// privileged mode: append host-path and plugins host-path volumes
			updatedVolumes = append(updatedVolumes, vol)
		} else if vol.Name != HostPods && vol.Name != HostPlugins {
			// non-privileged mode: append volumes that are not host-path and plugins host-path volumes
			updatedVolumes = append(updatedVolumes, vol)
		}
	}
	ds.Spec.Template.Spec.Volumes = updatedVolumes

	// Update with any pod config values
	if dpa.Spec.Configuration.NodeAgent.PodConfig != nil {
		// node-agent passes hostAliases on to the data mover and file system backup pods it creates
		ds.Spec.Template.Spec.HostAliases = dpa.Spec.Configuration.NodeAgent.PodConfig.HostAliases
		ds.Spec.Template.Spec.Tolerations = dpa.Spec.Configuration.NodeAgent.PodConfig.Tolerations
		if len(dpa.Spec.Configuration.NodeAgent.PodConfig.NodeSelector) != 0 {

			ds.Spec.Template.Spec.NodeSelector = dpa.Spec.Configuration.NodeAgent.PodConfig.NodeSelector
		}
		// add custom pod labels
		if dpa.Spec.Configuration.NodeAgent.PodConfig.Labels != nil {
			var err error
			ds.Spec.Template.Labels, err = common.AppendUniqueKeyTOfTMaps(ds.Spec.Template.Labels, dpa.Spec.Configuration.NodeAgent.PodConfig.Labels)
			if err != nil {
				return nil, fmt.Errorf("NodeAgent daemonset template custom label: %s", err)
			}
		}
	}

	// Apply user-provided resource labels and annotations
	// Note: NOT applied to Spec.Selector.MatchLabels as those are immutable after creation
	ds.Labels, ds.Annotations = applyResourceLabels(dpa, ds.Labels, ds.Annotations)
	ds.Spec.Template.Labels, ds.Spec.Template.Annotations = applyResourceLabels(dpa, ds.Spec.Template.Labels, ds.Spec.Template.Annotations)
	// Match the OADP-specific Velero NetworkPolicy without changing the
	// DaemonSet's immutable selector. Keep this identity despite custom labels.
	ds.Spec.Template.Labels["app.kubernetes.io/managed-by"] = common.OADPOperator

	// Re-assert selector labels to ensure template labels match selector
	// This prevents user resourceLabels from overriding selector-critical labels
	if ds.Spec.Selector != nil && ds.Spec.Selector.MatchLabels != nil {
		if ds.Spec.Template.Labels == nil {
			ds.Spec.Template.Labels = make(map[string]string)
		}
		for k, v := range ds.Spec.Selector.MatchLabels {
			ds.Spec.Template.Labels[k] = v
		}
	}

	ds.Annotations = applyResourceAnnotations(dpa, ds.Annotations)
	ds.Spec.Template.Annotations = applyResourceAnnotations(dpa, ds.Spec.Template.Annotations)

	// fetch nodeAgent container in order to customize it
	var nodeAgentContainer *corev1.Container
	for i, container := range ds.Spec.Template.Spec.Containers {
		if container.Name == common.NodeAgent {
			nodeAgentContainer = &ds.Spec.Template.Spec.Containers[i]

			nodeAgentContainer.SecurityContext = &corev1.SecurityContext{
				Privileged:               ptr.To(privileged),
				AllowPrivilegeEscalation: ptr.To(privileged),
			}

			nodeAgentContainer.SecurityContext.ReadOnlyRootFilesystem = ptr.To(true)

			if privileged {
				// update nodeAgent plugins volume mount host path only if privileged
				for v, volumeMount := range nodeAgentContainer.VolumeMounts {
					if volumeMount.Name == HostPlugins {
						nodeAgentContainer.VolumeMounts[v].MountPath = getPluginsHostPath(platformType)
					}
				}
			} else {
				// remove HostPods and HostPlugins volume mounts if not privileged
				var updatedVolumeMounts []corev1.VolumeMount
				for _, volumeMount := range nodeAgentContainer.VolumeMounts {
					if volumeMount.Name != HostPods && volumeMount.Name != HostPlugins {
						updatedVolumeMounts = append(updatedVolumeMounts, volumeMount)
					}
				}
				nodeAgentContainer.VolumeMounts = updatedVolumeMounts

				nodeAgentContainer.SecurityContext.Capabilities = &corev1.Capabilities{
					Drop: []corev1.Capability{"ALL"},
				}
			}

			nodeAgentContainer.VolumeMounts = append(nodeAgentContainer.VolumeMounts,
				// append certs volume mount
				corev1.VolumeMount{
					Name:      "certs",
					MountPath: "/etc/ssl/certs",
				},
				// used for short-lived credentials, inert if not used
				corev1.VolumeMount{
					Name:      "bound-sa-token",
					MountPath: "/var/run/secrets/openshift/serviceaccount",
					ReadOnly:  true,
				},
				// https://github.com/openshift/openshift-velero-plugin/blob/3c7ddab2c437c9ba120ff11f6972643931cfeb4c/velero-plugins/imagestream/registry.go#L58-L61
				corev1.VolumeMount{
					Name:      "credentials",
					MountPath: "/tmp/credentials",
					ReadOnly:  false,
				},
				// Ensure /home/velero is writable
				corev1.VolumeMount{
					Name:      "home-velero",
					MountPath: "/home/velero",
					ReadOnly:  false,
				},
				// Ensure /tmp is writable
				corev1.VolumeMount{
					Name:      "tmp",
					MountPath: "/tmp",
					ReadOnly:  false,
				},
			)

			// append PodConfig envs to nodeAgent container
			if dpa.Spec.Configuration.NodeAgent.PodConfig != nil && dpa.Spec.Configuration.NodeAgent.PodConfig.Env != nil {
				nodeAgentContainer.Env = common.AppendUniqueEnvVars(nodeAgentContainer.Env, dpa.Spec.Configuration.NodeAgent.PodConfig.Env)
			}

			// append env vars to the nodeAgent container
			nodeAgentContainer.Env = common.AppendUniqueEnvVars(nodeAgentContainer.Env, proxy.ReadProxyVarsFromEnv())

			// Add Azure workload identity environment variables if configured
			azureClientID := os.Getenv(stsflow.ClientIDEnvKey)
			if azureClientID != "" && os.Getenv(stsflow.TenantIDEnvKey) != "" && os.Getenv(stsflow.SubscriptionIDEnvKey) != "" {
				// Use envFrom to reference the secret containing Azure workload identity env vars
				if nodeAgentContainer.EnvFrom == nil {
					nodeAgentContainer.EnvFrom = []corev1.EnvFromSource{}
				}
				nodeAgentContainer.EnvFrom = append(nodeAgentContainer.EnvFrom, corev1.EnvFromSource{
					SecretRef: &corev1.SecretEnvSource{
						LocalObjectReference: corev1.LocalObjectReference{
							Name: stsflow.AzureWorkloadIdentitySecretName,
						},
					},
				})
				r.Log.Info("Added Azure workload identity secret reference to NodeAgent container")
			}

			imagePullPolicy, err := common.GetImagePullPolicy(dpa.Spec.ImagePullPolicy, getVeleroImage(dpa))
			if err != nil {
				r.Log.Error(err, "imagePullPolicy regex failed")
			}

			nodeAgentContainer.ImagePullPolicy = imagePullPolicy
			setContainerDefaults(nodeAgentContainer)

			// append data mover prepare timeout and resource timeout to nodeAgent container args
			if dpa.Spec.Configuration.NodeAgent.DataMoverPrepareTimeout != nil {
				nodeAgentContainer.Args = append(nodeAgentContainer.Args, fmt.Sprintf("--data-mover-prepare-timeout=%s", dpa.Spec.Configuration.NodeAgent.DataMoverPrepareTimeout.Duration))
			}
			if dpa.Spec.Configuration.NodeAgent.ResourceTimeout != nil {
				nodeAgentContainer.Args = append(nodeAgentContainer.Args, fmt.Sprintf("--resource-timeout=%s", dpa.Spec.Configuration.NodeAgent.ResourceTimeout.Duration))
			}

			if dpa.Spec.LogFormat != "" {
				nodeAgentContainer.Args = append(nodeAgentContainer.Args, fmt.Sprintf("--log-format=%s", dpa.Spec.LogFormat))
			}

			if dpa.Spec.Configuration.Velero.LogLevel != "" {
				nodeAgentContainer.Args = append(nodeAgentContainer.Args, fmt.Sprintf("--log-level=%s", dpa.Spec.Configuration.Velero.LogLevel))
			}

			if len(dpa.Spec.Configuration.NodeAgent.ExtraArgs) > 0 {
				nodeAgentContainer.Args = common.MergeExtraArgs(nodeAgentContainer.Args, dpa.Spec.Configuration.NodeAgent.ExtraArgs)
			}

			// Apply unsupported server args from the specified ConfigMap.
			// This will completely override any previously set args for the node-agent server.
			// If the ConfigMap exists and is not empty, its key-value pairs will be used as the new CLI arguments.
			if configMapName, ok := dpa.Annotations[common.UnsupportedNodeAgentServerArgsAnnotation]; ok {
				if configMapName != "" {
					unsupportedServerArgsCM := corev1.ConfigMap{}
					if err := r.Get(r.Context, types.NamespacedName{Namespace: dpa.Namespace, Name: configMapName}, &unsupportedServerArgsCM); err != nil {
						return nil, err
					}
					common.ApplyUnsupportedServerArgsOverride(nodeAgentContainer, unsupportedServerArgsCM, common.NodeAgent)
				}
			}

			break
		}
	}

	// attach DNS policy and config if enabled
	ds.Spec.Template.Spec.DNSPolicy = dpa.Spec.PodDnsPolicy
	if !reflect.DeepEqual(dpa.Spec.PodDnsConfig, corev1.PodDNSConfig{}) {
		ds.Spec.Template.Spec.DNSConfig = &dpa.Spec.PodDnsConfig
	}

	providerNeedsDefaultCreds, err := r.noDefaultCredentials()
	if err != nil {
		return nil, err
	}

	credentials.AppendCloudProviderVolumes(dpa, ds, providerNeedsDefaultCreds)

	setPodTemplateSpecDefaults(&ds.Spec.Template)
	if ds.Spec.UpdateStrategy.Type == appsv1.RollingUpdateDaemonSetStrategyType {
		ds.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateDaemonSet{
			MaxUnavailable: &intstr.IntOrString{
				Type:   intstr.Int,
				IntVal: 1,
			},
			MaxSurge: &intstr.IntOrString{
				Type:   intstr.Int,
				IntVal: 0,
			},
		}
	}
	if ds.Spec.RevisionHistoryLimit == nil {
		ds.Spec.RevisionHistoryLimit = ptr.To(int32(10))
	}

	return ds, nil
}

// This is needed to remove fsRestoreHelperCM added in OADP 1.4 and earlier.
func (r *DataProtectionApplicationReconciler) ReconcileFsRestoreHelperConfig(log logr.Logger) (bool, error) {
	cmName := types.NamespacedName{Name: FsRestoreHelperCM, Namespace: r.NamespacedName.Namespace}
	fsRestoreHelperCM := corev1.ConfigMap{}
	err := r.Get(r.Context, cmName, &fsRestoreHelperCM)
	if err != nil && !errors.IsNotFound(err) {
		return false, err
	}
	if errors.IsNotFound(err) {
		return true, nil
	}
	deleteContext := context.Background()
	if err := r.Delete(deleteContext, &fsRestoreHelperCM); err != nil {
		if errors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}
	r.EventRecorder.Event(&fsRestoreHelperCM, corev1.EventTypeNormal, "DeletedFsRestoreHelperConfigMap", "FsRestoreHelper config map deleted")

	return true, nil
}

// getPlatformType fetches the cluster infrastructure object and returns the platform type.
func (r *DataProtectionApplicationReconciler) getPlatformType() (string, error) {
	infra := &configv1.Infrastructure{}
	key := types.NamespacedName{Name: Cluster}
	if err := r.Get(r.Context, key, infra); err != nil {
		return "", err
	}

	if platformStatus := infra.Status.PlatformStatus; platformStatus != nil {
		if platformType := platformStatus.Type; platformType != "" {
			return string(platformType), nil
		}
	}
	return "", nil
}
