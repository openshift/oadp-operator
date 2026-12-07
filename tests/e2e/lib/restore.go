package lib

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"time"

	velero "github.com/velero-io/velero/pkg/apis/velero/v1"
	velerov2alpha1 "github.com/velero-io/velero/pkg/apis/velero/v2alpha1"
	"github.com/velero-io/velero/pkg/cmd/util/downloadrequest"
	"github.com/velero-io/velero/pkg/cmd/util/output"
	"github.com/velero-io/velero/pkg/label"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func CreateRestoreFromBackup(ocClient client.Client, veleroNamespace, backupName, restoreName string) error {
	restore := velero.Restore{
		ObjectMeta: metav1.ObjectMeta{
			Name:      restoreName,
			Namespace: veleroNamespace,
		},
		Spec: velero.RestoreSpec{
			BackupName: backupName,
		},
	}

	return ocClient.Create(context.Background(), &restore)
}

func CreateCustomRestoreFromBackup(ocClient client.Client, veleroNamespace, backupName, restoreName string, includedResources, excludedResources []string, restoreHooks *velero.RestoreHooks) error {
	restoreSpec := velero.RestoreSpec{
		BackupName:        backupName,
		IncludedResources: includedResources,
		ExcludedResources: excludedResources,
	}

	// Only set hooks if provided (not nil)
	if restoreHooks != nil {
		restoreSpec.Hooks = *restoreHooks
	}

	restore := velero.Restore{
		ObjectMeta: metav1.ObjectMeta{
			Name:      restoreName,
			Namespace: veleroNamespace,
		},
		Spec: restoreSpec,
	}

	return ocClient.Create(context.Background(), &restore)
}

func GetRestore(c client.Client, namespace string, name string) (*velero.Restore, error) {
	restore := velero.Restore{}
	err := c.Get(context.Background(), client.ObjectKey{
		Namespace: namespace,
		Name:      name,
	}, &restore)
	if err != nil {
		return nil, err
	}
	return &restore, nil
}

// restorePhasesNotDone is the shared list of restore phases that indicate a restore is still in progress.
var restorePhasesNotDone = []velero.RestorePhase{
	velero.RestorePhaseNew,
	"ReadyToStart",
	velero.RestorePhaseInProgress,
	velero.RestorePhaseWaitingForPluginOperations,
	velero.RestorePhaseWaitingForPluginOperationsPartiallyFailed,
	velero.RestorePhaseFinalizing,
	velero.RestorePhaseFinalizingPartiallyFailed,
	"",
}

// IsRestorePhaseNotDone returns true if the given phase string represents a restore still in progress.
func IsRestorePhaseNotDone(phase string) bool {
	for _, notDonePhase := range restorePhasesNotDone {
		if phase == string(notDonePhase) {
			return true
		}
	}
	return false
}

func IsRestoreDone(ocClient client.Client, veleroNamespace, name string) wait.ConditionFunc {
	return func() (bool, error) {
		restore, err := GetRestore(ocClient, veleroNamespace, name)
		if err != nil {
			return false, err
		}
		if len(restore.Status.Phase) > 0 {
			log.Printf("restore phase: %s", restore.Status.Phase)
		}
		return !IsRestorePhaseNotDone(string(restore.Status.Phase)), nil

	}
}

// annotationRestoreBlockMode is stamped by the kubevirt-datamover-plugin's PVC
// RestoreItemAction onto the DataDownload it creates, recording whether the target
// PVC's volumeMode is Block. Mirrors the pattern of annotationExpectedBackupType in
// backup.go: a literal copy of the controller's own annotation key rather than an
// import, since these e2e tests don't otherwise depend on that module.
const annotationRestoreBlockMode = "kubevirt-datamover.io/restore-block-mode"

// GetDataDownloadForRestore returns the name, status.phase ("Completed"/"Failed"/etc.),
// and restore-block-mode annotation of the single DataDownload created for a
// kubevirt-datamover restore (labeled velero.io/restore-name=restoreName). Assumes
// exactly one DataDownload per restore (true for a single-disk VM). Proves the
// RestoreItemAction plugin actually engaged the datamover path rather than a normal
// restore falling through some other way, and which volumeMode it restored onto.
func GetDataDownloadForRestore(ocClient client.Client, veleroNamespace, restoreName string) (dataDownloadName, phase string, blockMode bool, err error) {
	list := velerov2alpha1.DataDownloadList{}
	err = ocClient.List(context.Background(), &list, client.InNamespace(veleroNamespace), client.MatchingLabels{velero.RestoreNameLabel: restoreName})
	if err != nil {
		return "", "", false, fmt.Errorf("failed to list DataDownloads for restore %s: %w", restoreName, err)
	}
	if len(list.Items) != 1 {
		return "", "", false, fmt.Errorf("expected exactly 1 DataDownload for restore %s in %s, found %d", restoreName, veleroNamespace, len(list.Items))
	}
	dd := list.Items[0]
	return dd.Name, string(dd.Status.Phase), dd.Annotations[annotationRestoreBlockMode] == "true", nil
}

func IsRestoreCompletedSuccessfully(c *kubernetes.Clientset, ocClient client.Client, veleroNamespace, name string) (bool, error) {
	restore, err := GetRestore(ocClient, veleroNamespace, name)
	if err != nil {
		return false, err
	}
	if restore.Status.Phase == velero.RestorePhaseCompleted {
		return true, nil
	}
	return false, fmt.Errorf(
		"restore phase is: %s; expected: %s\nfailure reason: %s\nvalidation errors: %v\nvelero failure logs: %v",
		restore.Status.Phase, velero.RestorePhaseCompleted, restore.Status.FailureReason, restore.Status.ValidationErrors,
		GetVeleroContainerFailureLogs(c, veleroNamespace),
	)
}

// https://github.com/velero-io/velero/blob/11bfe82342c9f54c63f40d3e97313ce763b446f2/pkg/cmd/cli/restore/describe.go#L72-L78
func DescribeRestore(ocClient client.Client, namespace string, name string) string {
	restore, err := GetRestore(ocClient, namespace, name)
	if err != nil {
		return "could not get provided backup: " + err.Error()
	}
	details := true
	insecureSkipTLSVerify := true
	caCertFile := ""
	opts := metav1.ListOptions{LabelSelector: fmt.Sprintf("%s=%s", velero.RestoreNameLabel, label.GetValidName(restore.Name))}
	podvolumeRestoreList := &velero.PodVolumeRestoreList{}
	err = ocClient.List(context.Background(), podvolumeRestoreList, client.InNamespace(restore.Namespace), &client.ListOptions{Raw: &opts})
	if err != nil {
		log.Printf("error getting PodVolumeRestores for restore %s: %v\n", restore.Name, err)
	}

	return output.DescribeRestore(context.Background(), ocClient, restore, podvolumeRestoreList.Items, details, insecureSkipTLSVerify, caCertFile)
}

func RestoreLogs(c *kubernetes.Clientset, ocClient client.Client, namespace string, name string) (restoreLogs string) {
	insecureSkipTLSVerify := true
	caCertFile := ""
	// new io.Writer that store the logs in a string
	logs := &bytes.Buffer{}
	// new io.Writer that store the logs in a string
	// if a backup failed, this function may panic. Recover from the panic and return container logs
	defer func() {
		if r := recover(); r != nil {
			restoreLogs = recoverFromPanicLogs(c, namespace, r, "RestoreLogs")
		}
	}()
	if err := downloadrequest.StreamWithBSLCACert(context.Background(), ocClient, namespace, name, velero.DownloadTargetKindRestoreLog, logs, time.Minute, insecureSkipTLSVerify, caCertFile, "", ""); err != nil {
		return logs.String() + "\nfailed to stream restore logs: " + err.Error()
	}

	return logs.String()
}

func RestoreErrorLogs(c *kubernetes.Clientset, ocClient client.Client, namespace string, name string) []string {
	rl := RestoreLogs(c, ocClient, namespace, name)
	return errorLogsExcludingIgnored(rl)
}
