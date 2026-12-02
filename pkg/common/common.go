package common

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/go-logr/logr"
	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	"github.com/vmware-tanzu/velero/pkg/types"
	corev1 "k8s.io/api/core/v1"

	"github.com/openshift/oadp-operator/pkg/storage/aws"
)

const (
	// From config/default/kustomization.yaml namePrefix field
	OADPOperatorPrefix         = "openshift-adp-"
	Velero                     = "velero"
	NodeAgent                  = "node-agent"
	VeleroNamespace            = "oadp-operator"
	OADPOperator               = "oadp-operator"
	OADPOperatorVelero         = "oadp-operator-velero"
	OADPOperatorServiceAccount = OADPOperatorPrefix + "controller-manager"
	RegistryDeploymentLabel    = "openshift.io/oadp-registry"
	NodeAgentConfigMapPrefix   = "node-agent-"
	BackupRepoConfigMapPrefix  = "backup-repository-"
	RepoMaintConfigMapPrefix   = "repository-maintenance-"

	// DPANamespaceAllowlistConfigMapName is the name of the ConfigMap, in the
	// operator's own namespace, that lists namespaces allowed to reconcile a
	// DataProtectionApplication in AllNamespaces install mode.
	DPANamespaceAllowlistConfigMapName = "oadp-dpa-namespace-allowlist"
	// DPANamespaceAllowlistConfigMapKey is the ConfigMap key containing the
	// comma-, newline-, or whitespace-separated namespace names.
	DPANamespaceAllowlistConfigMapKey = "namespaces"
)

var DefaultRestoreResourcePriorities = types.Priorities{
	HighPriorities: []string{
		"securitycontextconstraints",
		"customresourcedefinitions",
		"klusterletconfigs.config.open-cluster-management.io",
		"managedcluster.cluster.open-cluster-management.io",
		"namespaces",
		"roles",
		"rolebindings",
		"clusterrolebindings",
		"klusterletaddonconfig.agent.open-cluster-management.io",
		"managedclusteraddon.addon.open-cluster-management.io",
		"storageclasses",
		"volumesnapshotclass.snapshot.storage.k8s.io",
		"volumesnapshotcontents.snapshot.storage.k8s.io",
		"volumesnapshots.snapshot.storage.k8s.io",
		"datauploads.velero.io",
		"persistentvolumes",
		"persistentvolumeclaims",
		"serviceaccounts",
		"secrets",
		"configmaps",
		"limitranges",
		"pods",
		"replicasets.apps",
		"clusterclasses.cluster.x-k8s.io",
		"endpoints",
		"services",
	},
	LowPriorities: []string{
		"clusterbootstraps.run.tanzu.vmware.com",
		"clusters.cluster.x-k8s.io",
		"clusterresourcesets.addons.cluster.x-k8s.io",
	},
}

// CI Plugin Image Synchronization
//
// Each image constant below corresponds to a RELATED_IMAGE_* environment variable
// in config/manager/manager.yaml. In production, OLM injects these from the CSV;
// during CI e2e tests, ci-operator substitutes them with freshly-built CI images
// so that tests always run against the latest plugin code.
//
// To keep CI substitutions in sync, every image here must have a matching pair of
// entries in the openshift/release ci-operator config for each OADP release branch:
//
//   1. A base_images entry that imports the image from the CI registry
//      (namespace: konveyor, name: <plugin>, tag: <branch or latest>).
//
//   2. An operator.substitutions entry that replaces the quay.io pullspec
//      in the CSV with the CI image reference.
//
// When adding, removing, or renaming a plugin image constant:
//   - Update the corresponding RELATED_IMAGE_* env var in config/manager/manager.yaml
//   - Update the base_images + operator.substitutions in openshift/release
//     ci-operator/config/openshift/oadp-operator/ for every affected branch config
//   - See https://github.com/openshift/oadp-operator/issues/2343 for background

// Images
const (
	VeleroImage                  = "quay.io/konveyor/velero:latest"
	OpenshiftPluginImage         = "quay.io/konveyor/openshift-velero-plugin:latest"
	AWSPluginImage               = "quay.io/konveyor/velero-plugin-for-aws:latest"
	LegacyAWSPluginImage         = "quay.io/konveyor/velero-plugin-for-legacy-aws:latest"
	AzurePluginImage             = "quay.io/konveyor/velero-plugin-for-microsoft-azure:latest"
	GCPPluginImage               = "quay.io/konveyor/velero-plugin-for-gcp:latest"
	RegistryImage                = "quay.io/konveyor/registry:latest"
	KubeVirtPluginImage          = "quay.io/konveyor/kubevirt-velero-plugin:latest"
	KubeVirtDatamoverPluginImage = "quay.io/konveyor/kubevirt-datamover-plugin:latest"
	HypershiftPluginImage        = "quay.io/redhat-user-workloads/ocp-art-tenant/oadp-hypershift-oadp-plugin-main:main"
)

// Plugin names
const (
	VeleroPluginForAWS       = "velero-plugin-for-aws"
	VeleroPluginForLegacyAWS = "velero-plugin-for-legacy-aws"
	VeleroPluginForAzure     = "velero-plugin-for-microsoft-azure"
	VeleroPluginForGCP       = "velero-plugin-for-gcp"
	VeleroPluginForOpenshift = "openshift-velero-plugin"
	KubeVirtPlugin           = "kubevirt-velero-plugin"
	KubeVirtDatamoverPlugin  = "kubevirt-datamover-plugin"
	HypershiftPlugin         = "hypershift-oadp-plugin"
)

// Environment Vars keys
const (
	LDLibraryPathEnvKey            = "LD_LIBRARY_PATH"
	VeleroNamespaceEnvKey          = "VELERO_NAMESPACE"
	VeleroScratchDirEnvKey         = "VELERO_SCRATCH_DIR"
	AWSSharedCredentialsFileEnvKey = "AWS_SHARED_CREDENTIALS_FILE"
	AzureCredentialsFileEnvKey     = "AZURE_CREDENTIALS_FILE"
	GCPCredentialsEnvKey           = "GOOGLE_APPLICATION_CREDENTIALS"
	HTTPProxyEnvVar                = "HTTP_PROXY"
	HTTPSProxyEnvVar               = "HTTPS_PROXY"
	NoProxyEnvVar                  = "NO_PROXY"
	LogLevelEnvVar                 = "LOG_LEVEL"
	LogFormatEnvVar                = "LOG_FORMAT"
)

// Unsupported Server Args annotation keys
const (
	UnsupportedVeleroServerArgsAnnotation    = "oadp.openshift.io/unsupported-velero-server-args"
	UnsupportedNodeAgentServerArgsAnnotation = "oadp.openshift.io/unsupported-node-agent-server-args"
)

// Volume permissions
const (
	// Owner and Group can read; Public do not have any permissions
	DefaultSecretPermission = int32(0440)
	// Owner can read and write; Group and Public can read
	DefaultProjectedPermission = int32(0644)
)

func AppendUniqueKeyTOfTMaps[T comparable](userLabels ...map[T]T) (map[T]T, error) {
	var base map[T]T
	for _, labels := range userLabels {
		if labels == nil {
			continue
		}
		if base == nil {
			base = make(map[T]T)
		}
		for k, v := range labels {
			if _, found := base[k]; !found {
				base[k] = v
			} else if base[k] != v {
				return nil, fmt.Errorf("conflicting key %v with value %v may not override %v", k, v, base[k])
			}
		}
	}
	return base, nil
}

// append env vars together where the first one wins
func AppendUniqueEnvVars(userEnvVars ...[]corev1.EnvVar) []corev1.EnvVar {
	base := []corev1.EnvVar{}
	for _, envVars := range userEnvVars {
		if envVars == nil {
			continue
		}
		for _, envVar := range envVars {
			if !containsEnvVar(base, envVar) {
				base = append(base, envVar)
			}
		}
	}
	return base
}

func containsEnvVar(envVars []corev1.EnvVar, envVar corev1.EnvVar) bool {
	for _, e := range envVars {
		if e.Name == envVar.Name {
			return true
		}
	}
	return false
}

func AppendUniqueValues[T comparable](slice []T, values ...T) []T {
	if values == nil || len(values) == 0 {
		return slice
	}
	slice = append(slice, values...)
	return RemoveDuplicateValues(slice)
}

type e struct{} // empty struct

func RemoveDuplicateValues[T comparable](slice []T) []T {
	if slice == nil {
		return nil
	}
	keys := make(map[T]e)
	list := []T{}
	for _, entry := range slice {
		if _, found := keys[entry]; !found { //add entry to list if not found in keys already
			keys[entry] = e{}
			list = append(list, entry)
		}
	}
	return list // return the result through the passed in argument
}

func AppendTTMapAsCopy[T comparable](add ...map[T]T) map[T]T {
	if add == nil || len(add) == 0 {
		return nil
	}
	base := map[T]T{}
	for k, v := range add[0] {
		base[k] = v
	}
	if len(add) == 1 {
		return base
	}
	for i := 1; i < len(add); i++ {
		for k, v := range add[i] {
			base[k] = v
		}
	}
	return base
}

// GetImagePullPolicy get imagePullPolicy for a container, based on its image, if an override is not provided.
// If override is provided, use the override imagePullPolicy.
// If image contains a sha256 or sha512 digest, use IfNotPresent; otherwise, Always.
// If an error occurs, Always is used.
// Reference: https://github.com/distribution/distribution/blob/v2.7.1/reference/reference.go
func GetImagePullPolicy(override *corev1.PullPolicy, image string) (corev1.PullPolicy, error) {
	if override != nil {
		return *override, nil
	}
	sha256regex, err := regexp.Compile("@sha256:[a-f0-9]{64}")
	if err != nil {
		return corev1.PullAlways, err
	}
	if sha256regex.Match([]byte(image)) {
		// image contains a sha256 digest
		return corev1.PullIfNotPresent, nil
	}
	sha512regex, err := regexp.Compile("@sha512:[a-f0-9]{128}")
	if err != nil {
		return corev1.PullAlways, err
	}
	if sha512regex.Match([]byte(image)) {
		// image contains a sha512 digest
		return corev1.PullIfNotPresent, nil
	}
	return corev1.PullAlways, nil
}

// GenerateCliArgsFromConfigMap generates CLI arguments from a ConfigMap.
//
// This function takes a ConfigMap and a CLI subcommand(s), and returns a slice of strings representing
// the CLI arguments from the subcommand(s) followed by the arguments from the ConfigMap.
// The function processes each key-value pair in the ConfigMap as follows:
//
//  1. If the ConfigMaps' key starts with single '-' or double '--', it is left unchanged.
//  2. If the key name does not start with `-` or `--`, then `--` is added as a prefix to the key.
//  3. If the ConfigMap value is "true" or "false" (case-insensitive), it is converted to lowercase
//     and used without single quotes surroundings (boolean value).
//  4. The formatted key-value pair is added to the result that is alphabetically sorted.
//
// Args:
//
//		configMap: A pointer to a corev1.ConfigMap containing key-value pairs.
//		cliSubCommand: The CLI subcommand(s) as a string, for example 'server'
//	                or 'node-agent', 'server'
//
// Returns:
//
//	A slice of strings representing the CLI arguments.
func GenerateCliArgsFromConfigMap(configMap *corev1.ConfigMap, cliSubCommand ...string) []string {

	var keyValueArgs []string

	// Iterate through each key-value pair in the ConfigMap
	for key, value := range configMap.Data {
		// Ensure the key is prefixed by "--" if it doesn't start with "--" or "-"
		if !strings.HasPrefix(key, "-") {
			key = fmt.Sprintf("--%s", key)
		}

		if strings.EqualFold(value, "true") || strings.EqualFold(value, "false") {
			// Convert true/false to lowercase if not surrounded by quotes - boolean
			value = strings.ToLower(value)
		}

		keyValueArgs = append(keyValueArgs, fmt.Sprintf("%s=%s", key, value))

	}
	// We ensure the flags are alphabetically sorted, so they
	// are always added to the cliSubCommand(s) the same way
	sort.Strings(keyValueArgs)

	// Append the formatted key-value pair to args
	cliSubCommand = append(cliSubCommand, keyValueArgs...)

	return cliSubCommand
}

// Apply Override unsupported Node agent Server Args
func ApplyUnsupportedServerArgsOverride(container *corev1.Container, unsupportedServerArgsCM corev1.ConfigMap, serverType string) {

	switch serverType {
	case NodeAgent:
		// if server args is set, override the default server args
		container.Args = GenerateCliArgsFromConfigMap(&unsupportedServerArgsCM, "node-agent", "server")

	case Velero:
		// if server args is set, override the default server args
		container.Args = GenerateCliArgsFromConfigMap(&unsupportedServerArgsCM, "server")
	}
}

// MergeExtraArgs merges extraArgs into a copy of the existing container args.
// Handles both --flag=value and --flag value formats.
// If a flag already exists, its value is replaced on the first occurrence and
// subsequent duplicates are removed. New flags are appended in sorted order.
// Keys are normalized by stripping leading dashes; empty or whitespace-only keys are skipped.
func MergeExtraArgs(args []string, extraArgs map[string]string) []string {
	if len(extraArgs) == 0 {
		return args
	}

	normalized := normalizeExtraArgKeys(extraArgs)
	if len(normalized) == 0 {
		return args
	}

	replaced := make(map[string]bool, len(normalized))
	var result []string
	skip := false

	for i, arg := range args {
		if skip {
			skip = false
			continue
		}

		flagName := extractFlagName(arg)
		value, isExtra := normalized[flagName]
		if !isExtra {
			result = append(result, arg)
			continue
		}

		if replaced[flagName] {
			if !strings.Contains(arg, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				skip = true
			}
			continue
		}

		replaced[flagName] = true
		if strings.Contains(arg, "=") {
			result = append(result, fmt.Sprintf("--%s=%s", flagName, value))
		} else {
			result = append(result, arg)
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				result = append(result, value)
				skip = true
			}
		}
	}

	var extra []string
	for key, value := range normalized {
		if !replaced[key] {
			extra = append(extra, fmt.Sprintf("--%s=%s", key, value))
		}
	}
	sort.Strings(extra)
	result = append(result, extra...)

	return result
}

// normalizeExtraArgKeys strips leading dashes from map keys and skips
// empty or whitespace-only keys. This ensures keys like "--log-level"
// are treated the same as "log-level".
func normalizeExtraArgKeys(extraArgs map[string]string) map[string]string {
	normalized := make(map[string]string, len(extraArgs))
	for key, value := range extraArgs {
		key = strings.TrimLeft(key, "-")
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		normalized[key] = value
	}
	return normalized
}

// extractFlagName returns the flag name from an arg like --flag=value or --flag.
// Returns empty string for non-flag args (e.g. "server").
func extractFlagName(arg string) string {
	if !strings.HasPrefix(arg, "-") {
		return ""
	}
	arg = strings.TrimLeft(arg, "-")
	if idx := strings.Index(arg, "="); idx >= 0 {
		return arg[:idx]
	}
	return arg
}

// UpdateBackupStorageLocation updates the BackupStorageLocation spec and config.
//
//nolint:unparam // Keeping error return type for making the public function flexible for future usage
func UpdateBackupStorageLocation(bsl *velerov1.BackupStorageLocation, bslSpec velerov1.BackupStorageLocationSpec, logger logr.Logger) error {
	if bsl.ObjectMeta.Labels == nil {
		bsl.ObjectMeta.Labels = make(map[string]string)
	}

	bsl.ObjectMeta.Labels[RegistryDeploymentLabel] = "True"

	if bslSpec.Config == nil {
		bslSpec.Config = make(map[string]string)
	}

	{
		// While using Service Principal as Azure credentials, `storageAccountKeyEnvVar` value is not required to be set.
		// However, the registry deployment fails without a valid storage account key.
		// This logic prevents the registry pods from being deployed if Azure SP is used as an auth mechanism.
		if bslSpec.Provider == "azure" && bslSpec.Config["storageAccountKeyEnvVar"] == "" {
			bsl.ObjectMeta.Labels[RegistryDeploymentLabel] = "False"
		}

		if bslSpec.Provider == "aws" {

			// The AWS SDK expects the server providing S3 blobs to remove default ports
			// (80 for HTTP and 443 for HTTPS) before calculating a signature, and not
			// all S3-compatible services do this. Remove the ports here to avoid 403
			// errors from mismatched signatures.
			if s3Url, ok := bslSpec.Config["s3Url"]; ok && len(s3Url) > 0 {
				var err error
				if s3Url, err = aws.StripDefaultPorts(s3Url); err == nil {
					bslSpec.Config["s3Url"] = s3Url
				}
			}
			// Since the AWS SDK upgrade in velero-plugin-for-aws, data transfer to BSL bucket fails
			// if the chosen checksumAlgorithm doesn't work for the provider. Velero sets this to CRC32 if not
			// chosen by the user. We will set it empty string if checksumAlgorithm is not specified by the user
			// to bypass checksum calculation entirely. If your s3 provider supports checksum calculation,
			// then you should specify this value in the config.
			if _, ok := bslSpec.Config["checksumAlgorithm"]; !ok {
				bslSpec.Config["checksumAlgorithm"] = ""
			}

			// Auto-detect region for actual AWS S3 buckets (not S3-compatible storage)
			// This only applies when:
			// 1. No custom s3Url is configured (meaning it's real AWS S3)
			// 2. No region is already specified in the DPA spec config
			// 3. No region was previously auto-detected (stored in existing BSL)
			// 4. A bucket name is provided in ObjectStorage
			// If the bucket is recreated in a different region, delete the BSL to trigger re-detection.
			if _, hasS3Url := bslSpec.Config["s3Url"]; !hasS3Url {
				if _, hasRegion := bslSpec.Config["region"]; !hasRegion {
					if existingRegion := bsl.Spec.Config["region"]; existingRegion != "" {
						bslSpec.Config["region"] = existingRegion
					} else if bslSpec.ObjectStorage != nil && bslSpec.ObjectStorage.Bucket != "" {
						detectedRegion, err := aws.GetBucketRegion(bslSpec.ObjectStorage.Bucket)
						if err != nil {
							logger.Error(err, "Failed to auto-detect AWS bucket region", "bucket", bslSpec.ObjectStorage.Bucket)
						} else if detectedRegion != "" {
							logger.Info("Auto-detected AWS bucket region", "bucket", bslSpec.ObjectStorage.Bucket, "region", detectedRegion)
							bslSpec.Config["region"] = detectedRegion
						}
					}
				}
			}
		}
	}

	// Assign the updated spec to the BackupStorageLocation
	bsl.Spec = bslSpec

	return nil
}

// SortNodeSelectorTerms sorts MatchExpressions and MatchFields by key
// within each NodeSelectorTerm to ensure deterministic ordering. Without
// this, Go map iteration randomness in upstream kube.ToSystemAffinity
// produces non-deterministic ordering, which Kubernetes treats as a spec
// change and triggers unnecessary DaemonSet rollouts.
func SortNodeSelectorTerms(terms []corev1.NodeSelectorTerm) {
	cmpKey := func(a, b corev1.NodeSelectorRequirement) int {
		return cmp.Compare(a.Key, b.Key)
	}
	for i := range terms {
		slices.SortFunc(terms[i].MatchExpressions, cmpKey)
		slices.SortFunc(terms[i].MatchFields, cmpKey)
	}
}
