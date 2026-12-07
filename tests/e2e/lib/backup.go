package lib

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	velero "github.com/velero-io/velero/pkg/apis/velero/v1"
	velerov2alpha1 "github.com/velero-io/velero/pkg/apis/velero/v2alpha1"
	pkgbackup "github.com/velero-io/velero/pkg/backup"
	"github.com/velero-io/velero/pkg/cmd/util/downloadrequest"
	"github.com/velero-io/velero/pkg/cmd/util/output"
	"github.com/velero-io/velero/pkg/label"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/pointer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

func CreateBackupForNamespaces(ocClient client.Client, veleroNamespace, backupName string, namespaces []string, defaultVolumesToFsBackup bool, snapshotMoveData bool) error {
	backup := velero.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      backupName,
			Namespace: veleroNamespace,
		},
		Spec: velero.BackupSpec{
			IncludedNamespaces:       namespaces,
			DefaultVolumesToFsBackup: &defaultVolumesToFsBackup,
			SnapshotMoveData:         &snapshotMoveData,
		},
	}
	return ocClient.Create(context.Background(), &backup)
}

func CreateCustomBackupForNamespaces(ocClient client.Client, veleroNamespace, backupName string, namespaces []string, includedResources, excludedResources []string, defaultVolumesToFsBackup bool, snapshotMoveData bool) error {
	backup := velero.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      backupName,
			Namespace: veleroNamespace,
		},
		Spec: velero.BackupSpec{
			IncludedNamespaces:       namespaces,
			IncludedResources:        includedResources,
			ExcludedResources:        excludedResources,
			DefaultVolumesToFsBackup: &defaultVolumesToFsBackup,
			SnapshotMoveData:         &snapshotMoveData,
		},
	}
	return ocClient.Create(context.Background(), &backup)
}

const kubevirtVolumePolicyName = "kubevirt-volume-policy"

const kubevirtVolumePolicyData = `version: v1
volumePolicies:
  - conditions: {}
    action:
      type: custom
      parameters:
        datamover: kubevirt`

// EnsureKubevirtVolumePolicy creates (or updates) the volume policy ConfigMap
// that tells Velero to skip CSI snapshots for CBT-labeled PVCs, allowing the
// kubevirt-datamover-plugin BackupItemActionV2 to handle them instead.
func EnsureKubevirtVolumePolicy(ocClient client.Client, namespace string) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubevirtVolumePolicyName,
			Namespace: namespace,
		},
		Data: map[string]string{
			"policy.yaml": kubevirtVolumePolicyData,
		},
	}
	err := ocClient.Create(context.Background(), cm)
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			log.Printf("Volume policy ConfigMap %s already exists, updating", kubevirtVolumePolicyName)
			existing := &corev1.ConfigMap{}
			if getErr := ocClient.Get(context.Background(), client.ObjectKeyFromObject(cm), existing); getErr != nil {
				return fmt.Errorf("failed to get existing volume policy ConfigMap: %w", getErr)
			}
			existing.Data = cm.Data
			return ocClient.Update(context.Background(), existing)
		}
		return fmt.Errorf("failed to create volume policy ConfigMap: %w", err)
	}
	log.Printf("Created kubevirt volume policy ConfigMap %s/%s", namespace, kubevirtVolumePolicyName)
	return nil
}

// DeleteKubevirtVolumePolicy removes the volume policy ConfigMap.
func DeleteKubevirtVolumePolicy(ocClient client.Client, namespace string) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kubevirtVolumePolicyName,
			Namespace: namespace,
		},
	}
	err := ocClient.Delete(context.Background(), cm)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete volume policy ConfigMap: %w", err)
	}
	return nil
}

// CreateBackupWithVolumePolicy creates a backup that references the kubevirt
// volume policy ConfigMap via Spec.ResourcePolicy.
func CreateBackupWithVolumePolicy(ocClient client.Client, veleroNamespace, backupName string, namespaces []string, snapshotMoveData bool, annotations map[string]string) error {
	backup := velero.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:        backupName,
			Namespace:   veleroNamespace,
			Annotations: annotations,
		},
		Spec: velero.BackupSpec{
			IncludedNamespaces:       namespaces,
			DefaultVolumesToFsBackup: pointer.Bool(false),
			SnapshotMoveData:         &snapshotMoveData,
			ResourcePolicy: &corev1.TypedLocalObjectReference{
				Kind: "ConfigMap",
				Name: kubevirtVolumePolicyName,
			},
		},
	}
	return ocClient.Create(context.Background(), &backup)
}

const (
	// annotationDataUploadName and annotationExpectedBackupType mirror constants from
	// migtools/kubevirt-datamover-controller pkg/common/constants.go (AnnotationDataUploadName,
	// AnnotationExpectedBackupType). Not imported directly — that module isn't otherwise a
	// dependency of oadp-operator, and pulling it in just for two string constants isn't
	// worth the cross-repo coupling.
	annotationDataUploadName     = "velero.io/dataupload-name"
	annotationExpectedBackupType = "kubevirt-datamover.io/expected-backup-type"
)

// GetDataUploadForBackup returns the name and expected-backup-type annotation
// ("full"/"incremental") of the single DataUpload created for a kubevirt-datamover backup.
// Assumes exactly one DataUpload per backup (true for a single-disk VM).
func GetDataUploadForBackup(ocClient client.Client, veleroNamespace, backupName string) (dataUploadName, expectedType string, err error) {
	list := velerov2alpha1.DataUploadList{}
	err = ocClient.List(context.Background(), &list, client.InNamespace(veleroNamespace), client.MatchingLabels{velero.BackupNameLabel: backupName})
	if err != nil {
		return "", "", fmt.Errorf("failed to list DataUploads for backup %s: %w", backupName, err)
	}
	if len(list.Items) != 1 {
		return "", "", fmt.Errorf("expected exactly 1 DataUpload for backup %s in %s, found %d", backupName, veleroNamespace, len(list.Items))
	}
	du := list.Items[0]
	return du.Name, du.Annotations[annotationExpectedBackupType], nil
}

// ListDataUploadsForBackup returns every DataUpload created for a kubevirt-datamover
// backup, unlike GetDataUploadForBackup which assumes exactly one -- a multi-disk VM
// backup creates one DataUpload per disk, all sharing the same backup-name label.
func ListDataUploadsForBackup(ocClient client.Client, veleroNamespace, backupName string) ([]velerov2alpha1.DataUpload, error) {
	list := velerov2alpha1.DataUploadList{}
	err := ocClient.List(context.Background(), &list, client.InNamespace(veleroNamespace), client.MatchingLabels{velero.BackupNameLabel: backupName})
	if err != nil {
		return nil, fmt.Errorf("failed to list DataUploads for backup %s: %w", backupName, err)
	}
	return list.Items, nil
}

// CancelDataUploadsForBackup sets spec.cancel=true on every still-running DataUpload
// for backupName, signaling velero's node-agent datamover controller (a separate,
// always-healthy velero-native reconciler, not kdm-controller) to actually stop its
// upload rather than just asking `velero backup delete` to wait out the
// backups.velero.io/external-resources-finalizer -- confirmed live that the finalizer
// wait alone is not enough: `velero backup delete --confirm` can time out
// (context deadline exceeded) while the underlying DataUpload keeps uploading in the
// background, so by the time a later BeforeEach recreates the DPA, the orphaned
// DataUpload finishes and pushes a checkpoint into the shared per-suite BSL prefix --
// poisoning a LATER spec's backup-type classification (it finds this stale checkpoint
// and classifies its own backup as incremental instead of full). Call this BEFORE
// DeleteVeleroBackupAndRestore during a known-bug skip so the upload is actually torn
// down, not just requested to go away. Already-terminal DataUploads (Completed/Failed/
// Canceled) are left alone entirely -- setting cancel on one that already finished
// would do nothing useful and only adds noise. One already Canceling (cancel requested
// by an earlier call, not yet finished) is not re-patched, but IS still waited on below.
//
// Waits (bounded, 5s/2m) for each non-terminal DataUpload (freshly patched, or already
// Canceling) to actually reach a terminal phase before returning: setting
// spec.cancel=true only requests cancellation -- node-agent's own datamover
// controller still needs a reconcile tick to notice it, abort the in-flight upload,
// and write Canceled/Failed. Returning immediately after the patch would leave the
// caller's subsequent `velero backup delete` racing that same asynchronous
// cancellation with no better odds than before this function existed. A timeout here
// is returned as an error (not swallowed) so the caller's existing log-and-continue
// handling at the known-bug skip site still surfaces it, but does not turn an
// already-decided-to-skip spec into a hard failure -- cleanup during a known-bug skip
// is inherently best-effort.
func CancelDataUploadsForBackup(ocClient client.Client, veleroNamespace, backupName string) error {
	dataUploads, err := ListDataUploadsForBackup(ocClient, veleroNamespace, backupName)
	if err != nil {
		return err
	}
	var pending []string
	var patchErrs []error
	for i := range dataUploads {
		du := &dataUploads[i]
		switch du.Status.Phase {
		case velerov2alpha1.DataUploadPhaseCompleted, velerov2alpha1.DataUploadPhaseFailed,
			velerov2alpha1.DataUploadPhaseCanceled:
			// Truly terminal already -- nothing to patch or wait for.
			continue
		case velerov2alpha1.DataUploadPhaseCanceling:
			// Cancellation already requested (e.g. by an earlier call) but not
			// yet finished -- don't re-patch, but DO still wait for it below,
			// or a DataUpload caught mid-cancel would be silently dropped from
			// pending and this function would return before it actually
			// reaches a terminal phase.
			pending = append(pending, du.Name)
			continue
		}
		patch := client.MergeFrom(du.DeepCopy())
		du.Spec.Cancel = true
		// A patch failure on one DataUpload must not skip the rest -- a
		// multi-disk VM backup creates one DataUpload per disk, and this is a
		// best-effort cleanup during an already-decided-to-skip spec, so every
		// disk's upload should still get a cancel attempt (and be waited on
		// below if it succeeds) rather than bailing out on the first error.
		if err := ocClient.Patch(context.Background(), du, patch); err != nil {
			patchErrs = append(patchErrs, fmt.Errorf("failed to set cancel=true on DataUpload %s for backup %s: %w", du.Name, backupName, err))
			continue
		}
		pending = append(pending, du.Name)
	}
	if len(pending) == 0 {
		return errors.Join(patchErrs...)
	}
	var lastGetErr error
	pollErr := wait.PollUntilContextTimeout(context.Background(), 5*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		for _, name := range pending {
			du := velerov2alpha1.DataUpload{}
			if err := ocClient.Get(ctx, client.ObjectKey{Namespace: veleroNamespace, Name: name}, &du); err != nil {
				// Retried below (could be a transient API blip), but the
				// error is not silently discarded: if it turns out to be
				// persistent (RBAC, decode, etc.), the poll times out with
				// no better explanation than a bare "did not reach a
				// terminal phase" unless the actual Get error rides along.
				lastGetErr = err
				return false, nil
			}
			switch du.Status.Phase {
			case velerov2alpha1.DataUploadPhaseCompleted, velerov2alpha1.DataUploadPhaseFailed,
				velerov2alpha1.DataUploadPhaseCanceled:
			default:
				return false, nil
			}
		}
		return true, nil
	})
	if pollErr != nil {
		patchErrs = append(patchErrs, fmt.Errorf("DataUpload(s) %v for backup %s did not reach a terminal phase after cancel: %w", pending, backupName, errors.Join(pollErr, lastGetErr)))
	}
	return errors.Join(patchErrs...)
}

func GetBackup(c client.Client, namespace string, name string) (*velero.Backup, error) {
	backup := velero.Backup{}
	err := c.Get(context.Background(), client.ObjectKey{
		Namespace: namespace,
		Name:      name,
	}, &backup)
	if err != nil {
		return nil, err
	}
	return &backup, nil
}

// backupPhasesNotDone is the shared list of backup phases that indicate a backup is still in progress.
var backupPhasesNotDone = []velero.BackupPhase{
	velero.BackupPhaseNew,
	velero.BackupPhaseQueued,
	velero.BackupPhaseReadyToStart,
	velero.BackupPhaseInProgress,
	velero.BackupPhaseWaitingForPluginOperations,
	velero.BackupPhaseWaitingForPluginOperationsPartiallyFailed,
	velero.BackupPhaseFinalizing,
	velero.BackupPhaseFinalizingPartiallyFailed,
	"",
}

// IsBackupPhaseNotDone returns true if the given phase string represents a backup still in progress.
func IsBackupPhaseNotDone(phase string) bool {
	for _, notDonePhase := range backupPhasesNotDone {
		if phase == string(notDonePhase) {
			return true
		}
	}
	return false
}

func IsBackupDone(ocClient client.Client, veleroNamespace, name string) wait.ConditionFunc {
	return func() (bool, error) {
		backup, err := GetBackup(ocClient, veleroNamespace, name)
		if err != nil {
			return false, err
		}
		if len(backup.Status.Phase) > 0 {
			log.Printf("backup phase: %s", backup.Status.Phase)
		}
		return !IsBackupPhaseNotDone(string(backup.Status.Phase)), nil
	}
}

var kubevirtDMBackupGvr = schema.GroupVersionResource{
	Group:    "backup.kubevirt.io",
	Resource: "virtualmachinebackups",
	Version:  "v1alpha1",
}

var kubevirtDMBackupTrackerGvr = schema.GroupVersionResource{
	Group:    "backup.kubevirt.io",
	Resource: "virtualmachinebackuptrackers",
	Version:  "v1alpha1",
}

// logKubevirtDMResources lists VirtualMachineBackup and VirtualMachineBackupTracker
// CRs across all namespaces and logs their full YAML for debugging.
func logKubevirtDMResources(dynClient dynamic.Interface) {
	for _, gvr := range []schema.GroupVersionResource{kubevirtDMBackupGvr, kubevirtDMBackupTrackerGvr} {
		list, err := dynClient.Resource(gvr).Namespace("").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			log.Printf("unable to list %s: %v", gvr.Resource, err)
			continue
		}
		if len(list.Items) == 0 {
			log.Printf("no %s resources found", gvr.Resource)
			continue
		}
		for i := range list.Items {
			item := &list.Items[i]
			y, err := yaml.Marshal(item.Object)
			if err != nil {
				log.Printf("failed to marshal %s/%s to YAML: %v", item.GetNamespace(), item.GetName(), err)
				continue
			}
			log.Printf("--- %s %s/%s ---\n%s", gvr.Resource, item.GetNamespace(), item.GetName(), string(y))
		}
	}
}

// IsKubevirtDMBackupDone polls the Velero backup status and, on each iteration,
// logs the YAML of any VirtualMachineBackup or VirtualMachineBackupTracker CRs
// that the kubevirt-datamover-controller has created.
func IsKubevirtDMBackupDone(ocClient client.Client, dynClient dynamic.Interface, veleroNamespace, name string) wait.ConditionFunc {
	return func() (bool, error) {
		backup, err := GetBackup(ocClient, veleroNamespace, name)
		if err != nil {
			return false, err
		}
		if len(backup.Status.Phase) > 0 {
			log.Printf("backup phase: %s", backup.Status.Phase)
		}

		logKubevirtDMResources(dynClient)

		return !IsBackupPhaseNotDone(string(backup.Status.Phase)), nil
	}
}

func IsBackupCompletedSuccessfully(c *kubernetes.Clientset, ocClient client.Client, namespace string, name string) (bool, error) {
	backup, err := GetBackup(ocClient, namespace, name)
	if err != nil {
		return false, err
	}

	if backup.Status.Phase == velero.BackupPhaseCompleted {
		return true, nil
	}
	return false, fmt.Errorf(
		"backup phase is: %s; expected: %s\nfailure reason: %s\nvalidation errors: %v\nvelero failure logs: %v",
		backup.Status.Phase, velero.BackupPhaseCompleted, backup.Status.FailureReason, backup.Status.ValidationErrors,
		GetVeleroContainerFailureLogs(c, backup.Namespace),
	)
}

// https://github.com/velero-io/velero/blob/11bfe82342c9f54c63f40d3e97313ce763b446f2/pkg/cmd/cli/backup/describe.go#L77-L111
func DescribeBackup(ocClient client.Client, namespace string, name string) (backupDescription string) {
	backup, err := GetBackup(ocClient, namespace, name)
	if err != nil {
		return "could not get provided backup: " + err.Error()
	}
	details := true
	insecureSkipTLSVerify := true
	caCertFile := ""

	deleteRequestListOptions := pkgbackup.NewDeleteBackupRequestListOptions(backup.Name, string(backup.UID))
	deleteRequestList := &velero.DeleteBackupRequestList{}
	err = ocClient.List(context.Background(), deleteRequestList, client.InNamespace(backup.Namespace), &client.ListOptions{Raw: &deleteRequestListOptions})
	if err != nil {
		log.Printf("error getting DeleteBackupRequests for backup %s: %v\n", backup.Name, err)
	}

	opts := label.NewListOptionsForBackup(backup.Name)
	podVolumeBackupList := &velero.PodVolumeBackupList{}
	err = ocClient.List(context.Background(), podVolumeBackupList, client.InNamespace(backup.Namespace), &client.ListOptions{Raw: &opts})
	if err != nil {
		log.Printf("error getting PodVolumeBackups for backup %s: %v\n", backup.Name, err)
	}

	// output.DescribeBackup is a helper function from velero CLI that attempts to download logs for a backup.
	// if a backup failed, this function may panic. Recover from the panic and return string of backup object
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Recovered from panic in DescribeBackup: %v\n", r)
			log.Print("returning backup object instead")
			backupDescription = fmt.Sprint(backup)
		}
	}()
	return output.DescribeBackup(context.Background(), ocClient, backup, deleteRequestList.Items, podVolumeBackupList.Items, details, insecureSkipTLSVerify, caCertFile)
}

func BackupLogs(c *kubernetes.Clientset, ocClient client.Client, namespace string, name string) (backupLogs string) {
	insecureSkipTLSVerify := true
	caCertFile := ""
	// new io.Writer that store the logs in a string
	logs := &bytes.Buffer{}
	// new io.Writer that store the logs in a string
	// if a backup failed, this function may panic. Recover from the panic and return container logs
	defer func() {
		if r := recover(); r != nil {
			backupLogs = recoverFromPanicLogs(c, namespace, r, "BackupLogs")
		}
	}()
	if err := downloadrequest.StreamWithBSLCACert(context.Background(), ocClient, namespace, name, velero.DownloadTargetKindBackupLog, logs, time.Minute, insecureSkipTLSVerify, caCertFile, "", ""); err != nil {
		return logs.String() + "\nfailed to stream backup logs: " + err.Error()
	}

	return logs.String()
}

func BackupErrorLogs(c *kubernetes.Clientset, ocClient client.Client, namespace string, name string) []string {
	bl := BackupLogs(c, ocClient, namespace, name)
	return errorLogsExcludingIgnored(bl)
}

func GetBackupRepositoryList(c client.Client, namespace string) (*velero.BackupRepositoryList, error) {
	// initialize an empty list of BackupRepositories
	backupRepositoryList := &velero.BackupRepositoryList{
		Items: []velero.BackupRepository{},
	}
	// get the list of BackupRepositories in the given namespace
	err := c.List(context.Background(), backupRepositoryList, client.InNamespace(namespace))
	if err != nil {
		log.Printf("error getting BackupRepository list: %v", err)
		return nil, err
	}
	return backupRepositoryList, nil
}

func DeleteBackupRepository(c client.Client, namespace string, name string) error {
	backupRepository := &velero.BackupRepository{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
		},
	}
	err := c.Delete(context.Background(), backupRepository)
	if err != nil {
		return err
	}
	return nil
}

func DeleteBackup(c client.Client, namespace string, name string) error {
	err := c.Delete(context.Background(), &velero.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// DeleteBackupRepositories deletes all BackupRepositories in the given namespace.
func DeleteBackupRepositories(c client.Client, namespace string) error {
	log.Printf("Checking if backuprepository's exist in %s", namespace)

	backupRepos, err := GetBackupRepositoryList(c, namespace)
	if err != nil {
		return fmt.Errorf("failed to get BackupRepository list: %v", err)
	}
	if len(backupRepos.Items) == 0 {
		log.Printf("No BackupRepositories found in namespace %s", namespace)
		return nil
	}

	// Get a list of the BackupRepositories and delete all of them.
	for _, repo := range backupRepos.Items {
		log.Printf("backuprepository name is %s", repo.Name)
		err := DeleteBackupRepository(c, namespace, repo.Name)
		if err != nil {
			log.Printf("failed to delete BackupRepository %s: ", repo.Name)
			return err
		}
		log.Printf("Successfully deleted BackupRepository: %s", repo.Name)
	}

	return nil
}
