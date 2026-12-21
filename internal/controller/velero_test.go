package controller

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/google/go-cmp/cmp"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"github.com/operator-framework/operator-lib/proxy"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	velerov1 "github.com/velero-io/velero/pkg/apis/velero/v1"
	"github.com/velero-io/velero/pkg/util/kube"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	oadpclient "github.com/openshift/oadp-operator/pkg/client"
	"github.com/openshift/oadp-operator/pkg/common"
	"github.com/openshift/oadp-operator/pkg/credentials/stsflow"
)

const (
	proxyEnvKey                      = "HTTP_PROXY"
	proxyEnvValue                    = "http://proxy.example.com:8080"
	argsMetricsPortTest              = 69420
	defaultFileSystemBackupTimeout   = "--fs-backup-timeout=4h"
	defaultRestoreResourcePriorities = "--restore-resource-priorities=securitycontextconstraints,customresourcedefinitions,klusterletconfigs.config.open-cluster-management.io,managedcluster.cluster.open-cluster-management.io,namespaces,roles,rolebindings,clusterrolebindings,klusterletaddonconfig.agent.open-cluster-management.io,managedclusteraddon.addon.open-cluster-management.io,storageclasses,volumeattributesclasses.storage.k8s.io,volumesnapshotclass.snapshot.storage.k8s.io,volumesnapshotcontents.snapshot.storage.k8s.io,volumesnapshots.snapshot.storage.k8s.io,datauploads.velero.io,persistentvolumes,persistentvolumeclaims,serviceaccounts,secrets,configmaps,limitranges,pods,replicasets.apps,clusterclasses.cluster.x-k8s.io,endpoints,services,-,clusterbootstraps.run.tanzu.vmware.com,clusters.cluster.x-k8s.io,clusterresourcesets.addons.cluster.x-k8s.io"
	defaultDisableInformerCache      = "--disable-informer-cache=false"

	testNamespaceName        = "test-ns"
	testDpaName              = "test-DPA-CR"
	testVeleroDeploymentName = "test-velero-deployment"
)

var (
	veleroDeploymentLabel = map[string]string{
		"app.kubernetes.io/name":       common.Velero,
		"app.kubernetes.io/instance":   testDpaName,
		"app.kubernetes.io/managed-by": common.OADPOperator,
		"app.kubernetes.io/component":  Server,
		"component":                    "velero",
		oadpv1alpha1.OadpOperatorLabel: "True",
	}
	veleroPodLabelAppend        = map[string]string{"deploy": "velero"}
	veleroDeploymentMatchLabels = common.AppendTTMapAsCopy(veleroDeploymentLabel, veleroPodLabelAppend)
	veleroPodAnnotations        = map[string]string{
		"prometheus.io/scrape": "true",
		"prometheus.io/port":   "8085",
		"prometheus.io/path":   "/metrics",
	}
	veleroPodObjectMeta = metav1.ObjectMeta{
		Labels:      veleroDeploymentMatchLabels,
		Annotations: veleroPodAnnotations,
	}

	baseObjectMeta = metav1.ObjectMeta{
		Name:      testVeleroDeploymentName,
		Namespace: testNamespaceName,
		Labels:    veleroDeploymentLabel,
	}

	baseTypeMeta = metav1.TypeMeta{
		Kind:       "Deployment",
		APIVersion: appsv1.SchemeGroupVersion.String(),
	}

	baseEnvVars = []corev1.EnvVar{
		{Name: common.VeleroScratchDirEnvKey, Value: "/scratch"},
		{
			Name: common.VeleroNamespaceEnvKey,
			ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{
					APIVersion: "v1",
					FieldPath:  "metadata.namespace",
				},
			},
		},
		{Name: common.LDLibraryPathEnvKey, Value: "/plugins"},
		{Name: "OPENSHIFT_IMAGESTREAM_BACKUP", Value: "true"},
	}

	baseVolumeMounts = []corev1.VolumeMount{
		{Name: "plugins", MountPath: "/plugins", ReadOnly: true},
		{Name: "scratch", MountPath: "/scratch"},
		{Name: "certs", MountPath: "/etc/ssl/certs"},
		{Name: "bound-sa-token", MountPath: "/var/run/secrets/openshift/serviceaccount", ReadOnly: true},
		{Name: "tmp", MountPath: "/tmp"},
		{Name: "home", MountPath: "/home/velero"},
	}

	baseVolumes = []corev1.Volume{
		{
			Name:         "plugins",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name:         "scratch",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name:         "certs",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name:         "tmp",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
			Name:         "home",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
		{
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
					DefaultMode: ptr.To(common.DefaultProjectedPermission),
				},
			},
		},
	}
	baseContainer = corev1.Container{
		Image:           common.AWSPluginImage,
		Name:            common.VeleroPluginForAWS,
		ImagePullPolicy: corev1.PullAlways,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("500m"),
				corev1.ResourceMemory: resource.MustParse("128Mi"),
			},
		},
		TerminationMessagePath:   "/dev/termination-log",
		TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
		VolumeMounts: []corev1.VolumeMount{
			{MountPath: "/target", Name: "plugins"},
		},
	}

	allDefaultPluginsList = []oadpv1alpha1.DefaultPlugin{
		oadpv1alpha1.DefaultPluginAWS,
		oadpv1alpha1.DefaultPluginGCP,
		oadpv1alpha1.DefaultPluginMicrosoftAzure,
		oadpv1alpha1.DefaultPluginKubeVirt,
		oadpv1alpha1.DefaultPluginHypershift,
		oadpv1alpha1.DefaultPluginOpenShift,
		oadpv1alpha1.DefaultPluginCSI,
	}

	testVeleroDeployment = &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      testVeleroDeploymentName,
			Namespace: testNamespaceName,
		},
	}
)

type ReconcileVeleroControllerScenario struct {
	namespace string
	dpaName   string
	envVar    corev1.EnvVar
}

var _ = ginkgo.Describe("Test ReconcileVeleroDeployment function", func() {
	var (
		ctx                 = context.Background()
		currentTestScenario ReconcileVeleroControllerScenario
		updateTestScenario  = func(scenario ReconcileVeleroControllerScenario) {
			currentTestScenario = scenario
		}
	)

	ginkgo.AfterEach(func() {
		os.Unsetenv(currentTestScenario.envVar.Name)

		deployment := &appsv1.Deployment{}
		if k8sClient.Get(
			ctx,
			types.NamespacedName{
				Name:      common.Velero,
				Namespace: currentTestScenario.namespace,
			},
			deployment,
		) == nil {
			gomega.Expect(k8sClient.Delete(ctx, deployment)).To(gomega.Succeed())
		}

		dpa := &oadpv1alpha1.DataProtectionApplication{
			ObjectMeta: metav1.ObjectMeta{
				Name:      currentTestScenario.dpaName,
				Namespace: currentTestScenario.namespace,
			},
		}
		gomega.Expect(k8sClient.Delete(ctx, dpa)).To(gomega.Succeed())

		namespace := &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{
				Name: currentTestScenario.namespace,
			},
		}
		gomega.Expect(k8sClient.Delete(ctx, namespace)).To(gomega.Succeed())
	})

	ginkgo.DescribeTable("Check if Subscription Config environment variables are passed to Velero Containers",
		func(scenario ReconcileVeleroControllerScenario) {
			updateTestScenario(scenario)

			namespace := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: scenario.namespace,
				},
			}
			gomega.Expect(k8sClient.Create(ctx, namespace)).To(gomega.Succeed())

			dpa := &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      scenario.dpaName,
					Namespace: scenario.namespace,
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							NoDefaultBackupLocation: true,
						},
					},
				},
			}
			gomega.Expect(k8sClient.Create(ctx, dpa)).To(gomega.Succeed())

			// Subscription Config environment variables are passed to controller-manager Pod
			// https://github.com/operator-framework/operator-lifecycle-manager/blob/d8500d88932b17aa9b1853f0f26086f6ee6b35f9/doc/design/subscription-config.md
			os.Setenv(scenario.envVar.Name, scenario.envVar.Value)

			event := record.NewFakeRecorder(5)
			r := &DataProtectionApplicationReconciler{
				Client:  k8sClient,
				Scheme:  testEnv.Scheme,
				Context: ctx,
				NamespacedName: types.NamespacedName{
					Name:      scenario.dpaName,
					Namespace: scenario.namespace,
				},
				EventRecorder: event,
				dpa:           dpa,
			}
			result, err := r.ReconcileVeleroDeployment(logr.Discard())

			gomega.Expect(result).To(gomega.BeTrue())
			gomega.Expect(err).To(gomega.Not(gomega.HaveOccurred()))

			gomega.Expect(len(event.Events)).To(gomega.Equal(1))
			message := <-event.Events
			for _, word := range []string{"Normal", "VeleroDeploymentReconciled", "created"} {
				gomega.Expect(message).To(gomega.ContainSubstring(word))
			}

			deployment := &appsv1.Deployment{}
			err = k8sClient.Get(
				ctx,
				types.NamespacedName{
					Name:      common.Velero,
					Namespace: scenario.namespace,
				},
				deployment,
			)
			gomega.Expect(err).To(gomega.Not(gomega.HaveOccurred()))

			if slices.Contains(proxy.ProxyEnvNames, scenario.envVar.Name) {
				for _, container := range deployment.Spec.Template.Spec.Containers {
					gomega.Expect(container.Env).To(gomega.ContainElement(scenario.envVar))
				}
			} else {
				for _, container := range deployment.Spec.Template.Spec.Containers {
					gomega.Expect(container.Env).To(gomega.Not(gomega.ContainElement(scenario.envVar)))
				}
			}
		},
		ginkgo.Entry("Should add HTTP_PROXY environment variable to Velero Containers", ReconcileVeleroControllerScenario{
			namespace: "test-velero-environment-variables-1",
			dpaName:   "test-velero-environment-variables-1-dpa",
			envVar: corev1.EnvVar{
				Name:  "HTTP_PROXY",
				Value: "http://proxy.example.com:8080",
			},
		}),
		ginkgo.Entry("Should add HTTPS_PROXY environment variable to Velero Containers", ReconcileVeleroControllerScenario{
			namespace: "test-velero-environment-variables-2",
			dpaName:   "test-velero-environment-variables-2-dpa",
			envVar: corev1.EnvVar{
				Name:  "HTTPS_PROXY",
				Value: "localhost",
			},
		}),
		ginkgo.Entry("Should add NO_PROXY environment variable to Velero Containers", ReconcileVeleroControllerScenario{
			namespace: "test-velero-environment-variables-3",
			dpaName:   "test-velero-environment-variables-3-dpa",
			envVar: corev1.EnvVar{
				Name:  "NO_PROXY",
				Value: "1.1.1.1",
			},
		}),
		ginkgo.Entry("Should NOT add WRONG environment variable to Velero Containers", ReconcileVeleroControllerScenario{
			namespace: "test-velero-environment-variables-4",
			dpaName:   "test-velero-environment-variables-4-dpa",
			envVar: corev1.EnvVar{
				Name:  "WRONG",
				Value: "I do not know what is happening here",
			},
		}),
	)

})

func TestDPAReconciler_processCACertificatesForVelero(t *testing.T) {
	tests := []struct {
		name            string
		dpa             *oadpv1alpha1.DataProtectionApplication
		configMapName   string
		wantErr         bool
		wantVolume      bool
		wantVolumeMount bool
		wantEnvVar      bool
	}{
		{
			name: "should mount CA certificate ConfigMap and set AWS_CA_BUNDLE when certificates exist",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-dpa",
					Namespace: "test-ns",
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: []byte("test-ca-cert"),
									},
								},
							},
						},
					},
				},
			},
			configMapName:   caBundleConfigMapName,
			wantErr:         false,
			wantVolume:      true,
			wantVolumeMount: true,
			wantEnvVar:      true,
		},
		{
			name: "should not mount or set environment variables when no CA certificates exist",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-dpa",
					Namespace: "test-ns",
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
							},
						},
					},
				},
			},
			configMapName:   "", // No ConfigMap should be created
			wantErr:         false,
			wantVolume:      false,
			wantVolumeMount: false,
			wantEnvVar:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create fake client with the DPA and ConfigMap if needed
			objs := []client.Object{tt.dpa}
			if tt.configMapName != "" {
				configMap := &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      tt.configMapName,
						Namespace: tt.dpa.Namespace,
					},
					Data: map[string]string{
						caBundleFileName: "test-ca-cert",
					},
				}
				objs = append(objs, configMap)
			}

			fakeClient, err := getFakeClientFromObjects(objs...)
			if err != nil {
				t.Fatalf("error creating fake client: %v", err)
			}

			// Create reconciler
			r := &DataProtectionApplicationReconciler{
				Client:  fakeClient,
				Scheme:  fakeClient.Scheme(),
				Log:     logr.Discard(),
				Context: newContextForTest(),
				NamespacedName: types.NamespacedName{
					Namespace: tt.dpa.Namespace,
					Name:      tt.dpa.Name,
				},
				EventRecorder: record.NewFakeRecorder(10),
				dpa:           tt.dpa,
			}

			// Create test Velero deployment with proper container
			veleroDeployment := createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{})

			// Find the Velero container
			var veleroContainer *corev1.Container
			for i := range veleroDeployment.Spec.Template.Spec.Containers {
				if veleroDeployment.Spec.Template.Spec.Containers[i].Name == common.Velero {
					veleroContainer = &veleroDeployment.Spec.Template.Spec.Containers[i]
					break
				}
			}
			if veleroContainer == nil {
				t.Fatal("Velero container should be found in test deployment")
			}

			// Count original elements
			originalVolumeCount := len(veleroDeployment.Spec.Template.Spec.Volumes)
			originalVolumeMountCount := len(veleroContainer.VolumeMounts)
			originalEnvCount := len(veleroContainer.Env)

			// Call the actual function
			err = r.processCACertificatesForVelero(veleroDeployment, veleroContainer)

			// Check for errors
			if (err != nil) != tt.wantErr {
				t.Errorf("processCACertificatesForVelero() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			// Verify volume changes
			if tt.wantVolume {
				if len(veleroDeployment.Spec.Template.Spec.Volumes) != originalVolumeCount+1 {
					t.Errorf("Expected volume count to increase by 1, got %d, want %d", len(veleroDeployment.Spec.Template.Spec.Volumes), originalVolumeCount+1)
				}

				// Verify volume properties
				foundVolume := false
				for _, volume := range veleroDeployment.Spec.Template.Spec.Volumes {
					if volume.Name == caCertVolumeName {
						foundVolume = true
						if volume.ConfigMap == nil {
							t.Error("Expected ConfigMap volume source to be set")
						}
						if volume.ConfigMap.Name != tt.configMapName {
							t.Errorf("Expected ConfigMap name %s, got %s", tt.configMapName, volume.ConfigMap.Name)
						}
						break
					}
				}
				if !foundVolume {
					t.Errorf("Expected volume '%s' to be added", caCertVolumeName)
				}
			} else {
				if len(veleroDeployment.Spec.Template.Spec.Volumes) != originalVolumeCount {
					t.Errorf("Expected no volume changes, got %d, want %d", len(veleroDeployment.Spec.Template.Spec.Volumes), originalVolumeCount)
				}

				// Verify no CA certificate volume was added
				for _, volume := range veleroDeployment.Spec.Template.Spec.Volumes {
					if volume.Name == caCertVolumeName {
						t.Errorf("No %s volume should be present", caCertVolumeName)
					}
				}
			}

			// Verify volume mount changes
			if tt.wantVolumeMount {
				if len(veleroContainer.VolumeMounts) != originalVolumeMountCount+1 {
					t.Errorf("Expected volume mount count to increase by 1, got %d, want %d", len(veleroContainer.VolumeMounts), originalVolumeMountCount+1)
				}

				// Verify volume mount properties
				foundVolumeMount := false
				for _, volumeMount := range veleroContainer.VolumeMounts {
					if volumeMount.Name == caCertVolumeName {
						foundVolumeMount = true
						if volumeMount.MountPath != caCertMountPath {
							t.Errorf("Expected mount path %s, got %s", caCertMountPath, volumeMount.MountPath)
						}
						if !volumeMount.ReadOnly {
							t.Error("Expected volume mount to be read-only")
						}
						break
					}
				}
				if !foundVolumeMount {
					t.Errorf("Expected volume mount '%s' to be added", caCertVolumeName)
				}
			} else {
				if len(veleroContainer.VolumeMounts) != originalVolumeMountCount {
					t.Errorf("Expected no volume mount changes, got %d, want %d", len(veleroContainer.VolumeMounts), originalVolumeMountCount)
				}

				// Verify no CA certificate volume mount was added
				for _, volumeMount := range veleroContainer.VolumeMounts {
					if volumeMount.Name == caCertVolumeName {
						t.Errorf("No %s volume mount should be present", caCertVolumeName)
					}
				}
			}

			// Verify environment variable changes
			if tt.wantEnvVar {
				if len(veleroContainer.Env) != originalEnvCount+1 {
					t.Errorf("Expected env var count to increase by 1, got %d, want %d", len(veleroContainer.Env), originalEnvCount+1)
				}

				// Verify environment variable properties
				foundEnvVar := false
				for _, env := range veleroContainer.Env {
					if env.Name == "AWS_CA_BUNDLE" {
						foundEnvVar = true
						expectedCABundlePath := caCertMountPath + "/" + caBundleFileName
						if env.Value != expectedCABundlePath {
							t.Errorf("Expected AWS_CA_BUNDLE value %s, got %s", expectedCABundlePath, env.Value)
						}
						break
					}
				}
				if !foundEnvVar {
					t.Error("Expected AWS_CA_BUNDLE environment variable to be set")
				}
			} else {
				if len(veleroContainer.Env) != originalEnvCount {
					t.Errorf("Expected no env var changes, got %d, want %d", len(veleroContainer.Env), originalEnvCount)
				}

				// Verify no AWS_CA_BUNDLE environment variable was added
				for _, env := range veleroContainer.Env {
					if env.Name == "AWS_CA_BUNDLE" {
						t.Error("No AWS_CA_BUNDLE environment variable should be present")
					}
				}
			}
		})
	}
}

func pluginContainer(name, image string) corev1.Container {
	container := baseContainer
	container.SecurityContext = &corev1.SecurityContext{
		ReadOnlyRootFilesystem:   ptr.To(true),
		Privileged:               ptr.To(false),
		AllowPrivilegeEscalation: ptr.To(false),
	}
	container.Name = name
	container.Image = image
	return container
}

func deploymentVolumeSecret(name string) corev1.Volume {
	return corev1.Volume{
		Name: name,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  name,
				DefaultMode: ptr.To(int32(0440)),
			},
		},
	}
}

func createTestDpaWith(
	dpaAnnotations map[string]string,
	dpaSpec oadpv1alpha1.DataProtectionApplicationSpec,
) *oadpv1alpha1.DataProtectionApplication {
	return &oadpv1alpha1.DataProtectionApplication{
		ObjectMeta: metav1.ObjectMeta{
			Name:        testDpaName,
			Namespace:   testNamespaceName,
			Annotations: dpaAnnotations,
		},
		Spec: dpaSpec,
	}
}

type TestBuiltVeleroDeploymentOptions struct {
	args              []string
	customLabels      map[string]string
	labels            map[string]string
	annotations       map[string]string
	metricsPort       int
	initContainers    []corev1.Container
	volumes           []corev1.Volume
	volumeMounts      []corev1.VolumeMount
	env               []corev1.EnvVar
	dnsPolicy         corev1.DNSPolicy
	dnsConfig         *corev1.PodDNSConfig
	resourceLimits    corev1.ResourceList
	resourceRequests  corev1.ResourceList
	toleration        []corev1.Toleration
	nodeSelector      map[string]string
	loadAffinity      []corev1.NodeSelectorTerm
	priorityClassName string
	hostAliases       []corev1.HostAlias
}

func createTestBuiltVeleroDeployment(options TestBuiltVeleroDeploymentOptions) *appsv1.Deployment {
	testBuiltVeleroDeployment := &appsv1.Deployment{
		ObjectMeta: baseObjectMeta,
		TypeMeta:   baseTypeMeta,
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: veleroDeploymentMatchLabels},
			Replicas: ptr.To(int32(1)),
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxUnavailable: &intstr.IntOrString{Type: intstr.String, StrVal: "25%"},
					MaxSurge:       &intstr.IntOrString{Type: intstr.String, StrVal: "25%"},
				},
			},
			RevisionHistoryLimit:    ptr.To(int32(10)),
			ProgressDeadlineSeconds: ptr.To(int32(600)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: veleroPodObjectMeta,
				Spec: corev1.PodSpec{
					RestartPolicy:                 corev1.RestartPolicyAlways,
					ServiceAccountName:            common.Velero,
					TerminationGracePeriodSeconds: ptr.To(int64(30)),
					DNSPolicy:                     corev1.DNSClusterFirst,
					OS: &corev1.PodOS{
						Name: "linux",
					},
					Affinity: &corev1.Affinity{
						NodeAffinity: &corev1.NodeAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
								NodeSelectorTerms: []corev1.NodeSelectorTerm{
									{
										MatchExpressions: []corev1.NodeSelectorRequirement{
											{
												Key:      "kubernetes.io/os",
												Values:   []string{"windows"},
												Operator: corev1.NodeSelectorOpNotIn,
											},
										},
									},
								},
							},
						},
					},
					DeprecatedServiceAccount: common.Velero,
					SecurityContext:          &corev1.PodSecurityContext{},
					SchedulerName:            "default-scheduler",
					Containers: []corev1.Container{
						{
							Name:                     common.Velero,
							Image:                    common.VeleroImage,
							ImagePullPolicy:          corev1.PullAlways,
							TerminationMessagePath:   "/dev/termination-log",
							TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
							SecurityContext: &corev1.SecurityContext{
								ReadOnlyRootFilesystem:   ptr.To(true),
								Privileged:               ptr.To(false),
								AllowPrivilegeEscalation: ptr.To(false),
							},
							Ports: []corev1.ContainerPort{{
								Name:          "metrics",
								ContainerPort: 8085,
								Protocol:      corev1.ProtocolTCP,
							}},
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("500m"),
									corev1.ResourceMemory: resource.MustParse("128Mi"),
								},
							},
							Command:      []string{"/velero"},
							Args:         append([]string{"server"}, options.args...),
							VolumeMounts: baseVolumeMounts,
							Env:          baseEnvVars,
						},
					},
					Volumes:        baseVolumes,
					InitContainers: []corev1.Container{},
				},
			},
		},
	}

	if options.customLabels != nil {
		testBuiltVeleroDeployment.Labels = common.AppendTTMapAsCopy(testBuiltVeleroDeployment.Labels, options.customLabels)
		testBuiltVeleroDeployment.Spec.Selector.MatchLabels = common.AppendTTMapAsCopy(testBuiltVeleroDeployment.Spec.Selector.MatchLabels, options.customLabels)
		testBuiltVeleroDeployment.Spec.Template.Labels = common.AppendTTMapAsCopy(testBuiltVeleroDeployment.Spec.Template.Labels, options.customLabels)
	}

	if options.labels != nil {
		testBuiltVeleroDeployment.Spec.Template.Labels = common.AppendTTMapAsCopy(testBuiltVeleroDeployment.Spec.Template.Labels, options.labels)
	}

	if options.annotations != nil {
		testBuiltVeleroDeployment.Spec.Template.Annotations = common.AppendTTMapAsCopy(testBuiltVeleroDeployment.Spec.Template.Annotations, options.annotations)
	}

	if options.initContainers != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.InitContainers = options.initContainers
	}

	if options.volumes != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Volumes = append(baseVolumes, options.volumes...)
	}

	if options.volumeMounts != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Containers[0].VolumeMounts = append(baseVolumeMounts, options.volumeMounts...)
	}

	if options.env != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Containers[0].Env = options.env
	}

	if options.resourceLimits != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Containers[0].Resources.Limits = options.resourceLimits
	}

	if options.resourceRequests != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Containers[0].Resources.Requests = options.resourceRequests
	}

	if options.toleration != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Tolerations = options.toleration
	}

	if len(options.nodeSelector) > 0 {
		testBuiltVeleroDeployment.Spec.Template.Spec.NodeSelector = options.nodeSelector
	}

	if options.loadAffinity != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.Affinity = &corev1.Affinity{
			NodeAffinity: &corev1.NodeAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
					NodeSelectorTerms: options.loadAffinity,
				},
			},
		}
	}

	if options.metricsPort != 0 {
		testBuiltVeleroDeployment.Spec.Template.Annotations = common.AppendTTMapAsCopy(testBuiltVeleroDeployment.Spec.Template.Annotations, map[string]string{"prometheus.io/port": strconv.Itoa(options.metricsPort)})
		testBuiltVeleroDeployment.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort = int32(options.metricsPort)
	}

	if len(options.dnsPolicy) > 0 {
		testBuiltVeleroDeployment.Spec.Template.Spec.DNSPolicy = options.dnsPolicy
	}

	if options.dnsConfig != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.DNSConfig = options.dnsConfig
	}

	if len(options.priorityClassName) > 0 {
		testBuiltVeleroDeployment.Spec.Template.Spec.PriorityClassName = options.priorityClassName
	}

	if options.hostAliases != nil {
		testBuiltVeleroDeployment.Spec.Template.Spec.HostAliases = options.hostAliases
	}

	return testBuiltVeleroDeployment
}

// generateTestCACert generates a valid self-signed CA certificate for testing
func generateTestCACert(commonName string) []byte {
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Organization:  []string{"Test Org"},
			Country:       []string{"US"},
			Province:      []string{""},
			Locality:      []string{"Test City"},
			StreetAddress: []string{""},
			PostalCode:    []string{""},
			CommonName:    commonName,
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		IsCA:                  true,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}

	// Generate RSA private key
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}

	// Create certificate
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	if err != nil {
		panic(err)
	}

	// Encode to PEM
	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: certDER,
	})

	return certPEM
}

// validateCertificateBundle validates that a PEM certificate bundle can be parsed
func validateCertificateBundle(pemData []byte) (int, error) {
	pool := x509.NewCertPool()
	ok := pool.AppendCertsFromPEM(pemData)
	if !ok {
		return 0, fmt.Errorf("failed to parse any certificates from PEM data")
	}

	// Count certificates by parsing PEM blocks
	count := 0
	rest := pemData
	for len(rest) > 0 {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			count++
		}
	}

	return count, nil
}

func TestDPAReconciler_buildVeleroDeployment(t *testing.T) {
	// Generate valid test certificates
	awsTestCACert := generateTestCACert("AWS Test CA")
	dummy2TestCACert := generateTestCACert("dummy2 Test CA")
	cloudStorageTestCACert := generateTestCACert("CloudStorage Test CA")

	tests := []struct {
		name                 string
		dpa                  *oadpv1alpha1.DataProtectionApplication
		testProxy            bool
		clientObjects        []client.Object
		veleroDeployment     *appsv1.Deployment
		wantVeleroDeployment *appsv1.Deployment
		errorMessage         string
	}{
		{
			name:         "DPA CR is nil, error is returned",
			errorMessage: "DPA CR cannot be nil",
		},
		{
			name:         "Velero Deployment is nil, error is returned",
			dpa:          &oadpv1alpha1.DataProtectionApplication{},
			errorMessage: "velero deployment cannot be nil",
		},
		{
			name: "valid DPA CR, Velero Deployment is built with default args",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR, Velero Deployment is built with custom labels",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			veleroDeployment: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testVeleroDeploymentName,
					Namespace: testNamespaceName,
					Labels:    map[string]string{"foo": "bar"},
				},
			},
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				customLabels: map[string]string{"foo": "bar"},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with PodConfig Env, Velero Deployment is built with Container Env",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								Env: []corev1.EnvVar{
									{Name: "TEST_ENV", Value: "TEST_VALUE"},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				env: slices.Insert(baseEnvVars, 3, []corev1.EnvVar{{Name: "TEST_ENV", Value: "TEST_VALUE"}}...),
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with proxy Env, Velero Deployment is built with Container Env",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			testProxy:        true,
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				env: slices.Insert(baseEnvVars, 3, []corev1.EnvVar{
					{Name: proxyEnvKey, Value: proxyEnvValue},
					{Name: strings.ToLower(proxyEnvKey), Value: proxyEnvValue},
				}...),
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with PodConfig label, Velero Deployment is built with template labels",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								Labels: map[string]string{
									"thisIsVelero": "yes",
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				labels: map[string]string{"thisIsVelero": "yes"},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "invalid DPA CR with podConfig label, error is returned",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								Labels: map[string]string{
									"component": common.NodeAgent,
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			errorMessage:     "velero deployment template custom label: conflicting key component with value node-agent may not override velero",
		},
		{
			name: "valid DPA CR with Pod annotations, Velero Deployment is built with template annotations",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								Annotations: map[string]string{
									"test-annotation": "awesome annotation",
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				annotations: map[string]string{"test-annotation": "awesome annotation"},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with PodConfig PriorityClassName, Velero Deployment is built with PriorityClassName",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								PriorityClassName: "velero-critical",
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				priorityClassName: "velero-critical",
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with PodConfig but no PriorityClassName, Velero Deployment is built without PriorityClassName",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				priorityClassName: "",
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with noDefaultBackupLocation, all default plugins and unsupportedOverrides operatorType MTC, Velero Deployment is built with secret volumes",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							NoDefaultBackupLocation: true,
							DefaultPlugins:          allDefaultPluginsList,
						},
					},
					UnsupportedOverrides: map[oadpv1alpha1.UnsupportedImageKey]string{
						oadpv1alpha1.OperatorTypeKey: oadpv1alpha1.OperatorTypeMTC,
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{
					pluginContainer(common.VeleroPluginForAWS, common.AWSPluginImage),
					pluginContainer(common.VeleroPluginForGCP, common.GCPPluginImage),
					pluginContainer(common.VeleroPluginForAzure, common.AzurePluginImage),
					pluginContainer(common.KubeVirtPlugin, common.KubeVirtPluginImage),
					pluginContainer(common.HypershiftPlugin, common.HypershiftPluginImage),
					pluginContainer(common.VeleroPluginForOpenshift, common.OpenshiftPluginImage),
				},
				volumes: []corev1.Volume{
					deploymentVolumeSecret("cloud-credentials"),
					deploymentVolumeSecret("cloud-credentials-gcp"),
					deploymentVolumeSecret("cloud-credentials-azure"),
				},
				volumeMounts: []corev1.VolumeMount{
					{Name: "cloud-credentials", MountPath: "/credentials"},
					{Name: "cloud-credentials-gcp", MountPath: "/credentials-gcp"},
					{Name: "cloud-credentials-azure", MountPath: "/credentials-azure"},
				},
				env: append(baseEnvVars, []corev1.EnvVar{
					{Name: common.AWSSharedCredentialsFileEnvKey, Value: "/credentials/cloud"},
					{Name: common.GCPCredentialsEnvKey, Value: "/credentials-gcp/cloud"},
					{Name: common.AzureCredentialsFileEnvKey, Value: "/credentials-azure/cloud"},
				}...),
				args: []string{
					"--features=EnableCSI",
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Unsupported Server Args, Velero Deployment is built with Unsupported Server Args",
			dpa: createTestDpaWith(
				map[string]string{common.UnsupportedVeleroServerArgsAnnotation: "unsupported-server-args-cm"},
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			clientObjects: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "unsupported-server-args-cm",
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						"unsupported-arg":      "value1",
						"unsupported-bool-arg": "True",
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--unsupported-arg=value1",
					"--unsupported-bool-arg=true",
				},
			}),
		},
		{
			name: "valid DPA CR with Empty String Unsupported Server Args, Velero Deployment is built with default args",
			dpa: createTestDpaWith(
				map[string]string{common.UnsupportedVeleroServerArgsAnnotation: ""},
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Unsupported Server Args and multiple options, Velero Deployment is built with Unsupported Server Args only",
			dpa: createTestDpaWith(
				map[string]string{common.UnsupportedVeleroServerArgsAnnotation: "unsupported-server-args-cm"},
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DisableInformerCache:       ptr.To(true),
							DefaultSnapshotMoveData:    ptr.To(true),
							ItemOperationSyncFrequency: "7m",
						},
					},
				},
			),
			clientObjects: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "unsupported-server-args-cm",
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						"unsupported-arg":      "value1",
						"unsupported-bool-arg": "True",
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--unsupported-arg=value1",
					"--unsupported-bool-arg=true",
				},
			}),
		},
		{
			name: "valid DPA CR with Unsupported Server Args and missing ConfigMap, error is returned",
			dpa: createTestDpaWith(
				map[string]string{"oadp.openshift.io/unsupported-velero-server-args": "missing-unsupported-server-args-cm"},
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			errorMessage:     "configmaps \"missing-unsupported-server-args-cm\" not found",
		},
		{
			name: "valid DPA CR with ExtraArgs, Velero Deployment is built with extra args appended",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ExtraArgs: map[string]string{
								"custom-timeout": "30m",
								"another-flag":   "value1",
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
					"--another-flag=value1",
					"--custom-timeout=30m",
				},
			}),
		},
		{
			name: "valid DPA CR with ExtraArgs overriding a default, Velero Deployment is built with overridden value",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ExtraArgs: map[string]string{
								"fs-backup-timeout": "8h",
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--fs-backup-timeout=8h",
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with ExtraArgs and Unsupported Server Args, annotation takes priority",
			dpa: createTestDpaWith(
				map[string]string{common.UnsupportedVeleroServerArgsAnnotation: "unsupported-server-args-cm"},
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ExtraArgs: map[string]string{
								"custom-flag": "value1",
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "unsupported-server-args-cm",
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						"unsupported-arg": "value2",
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--unsupported-arg=value2",
				},
			}),
		},
		{
			name: "valid DPA CR with Args and ExtraArgs, ExtraArgs adds on top of Args",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							Args: &oadpv1alpha1.VeleroServerArgs{
								ServerFlags: oadpv1alpha1.ServerFlags{
									MetricsAddress: fmt.Sprintf(":%v", argsMetricsPortTest),
								},
							},
							ExtraArgs: map[string]string{
								"custom-flag":            "custom-value",
								"disable-informer-cache": "true",
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				metricsPort: argsMetricsPortTest,
				args: []string{
					fmt.Sprintf("--metrics-address=:%v", argsMetricsPortTest),
					"--fs-backup-timeout=4h0m0s",
					defaultRestoreResourcePriorities,
					"--disable-informer-cache=true",
					"--custom-flag=custom-value",
				},
			}),
		},
		{
			name: "valid DPA CR with ItemOperationSyncFrequency, Velero Deployment is built with ItemOperationSyncFrequency arg",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ItemOperationSyncFrequency: "5m",
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--item-operation-sync-frequency=5m",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with multiple options, Velero Deployment is built with multiple Args",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					LogFormat: oadpv1alpha1.LogFormatJSON,
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							LogLevel:                    logrus.InfoLevel.String(),
							ItemOperationSyncFrequency:  "5m",
							DefaultItemOperationTimeout: "2h",
							DefaultSnapshotMoveData:     ptr.To(false),
							NoDefaultBackupLocation:     true,
							DefaultVolumesToFsBackup:    ptr.To(true),
							DefaultPlugins:              []oadpv1alpha1.DefaultPlugin{oadpv1alpha1.DefaultPluginCSI},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--features=EnableCSI",
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--log-level",
					logrus.InfoLevel.String(),
					"--log-format=json",
					"--item-operation-sync-frequency=5m",
					"--default-item-operation-timeout=2h",
					"--default-snapshot-move-data=false",
					"--default-volumes-to-fs-backup=true",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with SnapshotMovedata false, Velero Deployment is built with SnapshotMovedata false",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultSnapshotMoveData: ptr.To(false),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--default-snapshot-move-data=false",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with SnapshotMovedata true, Velero Deployment is built with SnapshotMovedata true",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultSnapshotMoveData: ptr.To(true),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--default-snapshot-move-data=true",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with DefaultVolumesToFsBackup true (new field), Velero Deployment is built with default-volumes-to-fs-backup true",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultVolumesToFsBackup: ptr.To(true),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--default-volumes-to-fs-backup=true",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with DefaultVolumesToFSBackup true (deprecated field, backwards compat), Velero Deployment is built with default-volumes-to-fs-backup true",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultVolumesToFSBackup: ptr.To(true),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--default-volumes-to-fs-backup=true",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with both DefaultVolumesToFsBackup and DefaultVolumesToFSBackup set, new field takes precedence",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultVolumesToFsBackup: ptr.To(false),
							DefaultVolumesToFSBackup: ptr.To(true), // deprecated, should be ignored
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--default-volumes-to-fs-backup=false",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with DisableInformerCache true, Velero Deployment is built with DisableInformerCache true",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DisableInformerCache: ptr.To(true),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--disable-informer-cache=true",
				},
			}),
		},
		{
			name: "valid DPA CR with DisableInformerCache false, Velero Deployment is built with DisableInformerCache false",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DisableInformerCache: ptr.To(false),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with ItemBlockWorkerCount set to 2, Velero Deployment is built with ItemBlockWorkerCount set to 2",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ItemBlockWorkerCount: 2,
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
					"--item-block-worker-count=2",
				},
			}),
		},
		{
			name: "valid DPA CR with ConcurrentBackups set to 2, Velero Deployment is built with ConcurrentBackups set to 2",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ConcurrentBackups: 2,
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
					"--concurrent-backups=2",
				},
			}),
		},
		{
			name: "valid DPA CR with DefaultItemOperationTimeout, Velero Deployment is built with DefaultItemOperationTimeout arg",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultItemOperationTimeout: "2h",
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--default-item-operation-timeout=2h",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with log level, Velero Deployment is built with log level arg",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							LogLevel: logrus.InfoLevel.String(),
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--log-level",
					logrus.InfoLevel.String(),
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "invalid DPA CR with log level, error is returned",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							LogLevel: logrus.InfoLevel.String() + "typo",
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			errorMessage:     "invalid log level infotypo, use: trace, debug, info, warning, error, fatal, or panic",
		},
		{
			name: "valid DPA CR with BackupRepository config, Velero Deployment is built with BackupRepository configmap arg",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
						NodeAgent: &oadpv1alpha1.NodeAgentConfig{
							KopiaRepoOptions: oadpv1alpha1.KopiaRepoOptions{
								CacheLimitMB:            ptr.To(int64(4096)),
								FullMaintenanceInterval: "fastGC",
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
					"--backup-repository-configmap=backup-repository-test-DPA-CR",
				},
			}),
		},
		{
			name: "valid DPA CR with RepositoryMaintenance, Velero Deployment is built with RepositoryMaintenance arg",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
						NodeAgent: &oadpv1alpha1.NodeAgentConfig{
							NodeAgentCommonFields: oadpv1alpha1.NodeAgentCommonFields{
								Enable: ptr.To(true),
							},
						},
						RepositoryMaintenance: map[string]oadpv1alpha1.RepositoryMaintenanceConfig{
							"global": {
								LoadAffinityConfig: []*oadpv1alpha1.LoadAffinity{
									{
										NodeSelector: metav1.LabelSelector{
											MatchLabels: map[string]string{"app.kubernetes.io/name": "test-dpa"},
										},
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
					"--repo-maintenance-job-configmap=repository-maintenance-test-DPA-CR",
				},
			}),
		},
		{
			name: "valid DPA CR with ResourceTimeout, Velero Deployment is built with ResourceTimeout arg",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ResourceTimeout: "5m",
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--resource-timeout=5m",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero resource allocations, Velero Deployment is built with resource allocations",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceCPU:              resource.MustParse("2"),
										corev1.ResourceMemory:           resource.MustParse("700Mi"),
										corev1.ResourceEphemeralStorage: resource.MustParse("400Mi"),
									},
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:              resource.MustParse("1"),
										corev1.ResourceMemory:           resource.MustParse("256Mi"),
										corev1.ResourceEphemeralStorage: resource.MustParse("300Mi"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceLimits: corev1.ResourceList{
					corev1.ResourceCPU:              resource.MustParse("2"),
					corev1.ResourceMemory:           resource.MustParse("700Mi"),
					corev1.ResourceEphemeralStorage: resource.MustParse("400Mi"),
				},
				resourceRequests: corev1.ResourceList{
					corev1.ResourceCPU:              resource.MustParse("1"),
					corev1.ResourceMemory:           resource.MustParse("256Mi"),
					corev1.ResourceEphemeralStorage: resource.MustParse("300Mi"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero cpu limit, Velero Deployment is built with cpu limit",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("2"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceLimits: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("2"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero cpu request, Velero Deployment is built with cpu request",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU: resource.MustParse("2"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceRequests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("2"),
					corev1.ResourceMemory: resource.MustParse("128Mi"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero memory limit, Velero Deployment is built with memory limit",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceMemory: resource.MustParse("128Mi"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceLimits: corev1.ResourceList{
					corev1.ResourceMemory: resource.MustParse("128Mi"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero memory request, Velero Deployment is built with memory request",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceRequests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("500m"),
					corev1.ResourceMemory: resource.MustParse("256Mi"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero ephemeral-storage limit, Velero Deployment is built with ephemeral-storage limit",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Limits: corev1.ResourceList{
										corev1.ResourceEphemeralStorage: resource.MustParse("400Mi"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceLimits: corev1.ResourceList{
					corev1.ResourceEphemeralStorage: resource.MustParse("400Mi"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero ephemeral-storage request, Velero Deployment is built with ephemeral-storage request",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								ResourceAllocations: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceEphemeralStorage: resource.MustParse("300Mi"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				resourceRequests: corev1.ResourceList{
					corev1.ResourceCPU:              resource.MustParse("500m"),
					corev1.ResourceMemory:           resource.MustParse("128Mi"),
					corev1.ResourceEphemeralStorage: resource.MustParse("300Mi"),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero tolerations, Velero Deployment is built with tolerations",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								Tolerations: []corev1.Toleration{
									{
										Key:      "key1",
										Operator: "Equal",
										Value:    "value1",
										Effect:   "NoSchedule",
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				toleration: []corev1.Toleration{
					{
						Key:      "key1",
						Operator: "Equal",
						Value:    "value1",
						Effect:   "NoSchedule",
					},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero nodeselector, Velero Deployment is built with nodeselector",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								NodeSelector: map[string]string{"foo": "bar"},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				nodeSelector: map[string]string{"foo": "bar"},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero nodeselector and loadAffinity, Velero Deployment is built with nodeselector and loadAffinity",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								NodeSelector: map[string]string{"foo": "bar"},
							},
							LoadAffinityConfig: []*oadpv1alpha1.LoadAffinity{
								{
									NodeSelector: metav1.LabelSelector{
										MatchLabels: map[string]string{"foos": "bars"},
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				nodeSelector: map[string]string{"foo": "bar"},
				loadAffinity: []corev1.NodeSelectorTerm{
					{
						MatchExpressions: []corev1.NodeSelectorRequirement{
							{
								Key:      "foos",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"bars"},
							},
						},
					},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero loadAffinity, Velero Deployment is built with loadAffinity",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							LoadAffinityConfig: []*oadpv1alpha1.LoadAffinity{
								{
									NodeSelector: metav1.LabelSelector{
										MatchLabels: map[string]string{"foos": "bars"},
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				loadAffinity: []corev1.NodeSelectorTerm{
					{
						MatchExpressions: []corev1.NodeSelectorRequirement{
							{
								Key:      "foos",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"bars"},
							},
						},
					},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero loadAffinity with StorageClass, Velero Deployment is built with loadAffinity",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							LoadAffinityConfig: []*oadpv1alpha1.LoadAffinity{
								{
									NodeSelector: metav1.LabelSelector{
										MatchLabels: map[string]string{"node-type": "fast-storage"},
									},
									StorageClass: "gp3-csi",
								},
								{
									NodeSelector: metav1.LabelSelector{
										MatchLabels: map[string]string{"node-type": "general"},
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				loadAffinity: []corev1.NodeSelectorTerm{
					{
						MatchExpressions: []corev1.NodeSelectorRequirement{
							{
								Key:      "node-type",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"fast-storage"},
							},
						},
					},
					{
						MatchExpressions: []corev1.NodeSelectorRequirement{
							{
								Key:      "node-type",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"general"},
							},
						},
					},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with complex Velero loadAffinity, Velero Deployment is built with loadAffinity",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							LoadAffinityConfig: []*oadpv1alpha1.LoadAffinity{
								{
									NodeSelector: metav1.LabelSelector{
										MatchLabels: map[string]string{
											"zone": "east",
										},
										MatchExpressions: []metav1.LabelSelectorRequirement{
											{
												Key:      "disk-type",
												Operator: metav1.LabelSelectorOpIn,
												Values:   []string{"ssd", "nvme"},
											},
											{
												Key:      "gpu",
												Operator: metav1.LabelSelectorOpDoesNotExist,
											},
										},
									},
								},
								{
									NodeSelector: metav1.LabelSelector{
										MatchExpressions: []metav1.LabelSelectorRequirement{
											{
												Key:      "instance-type",
												Operator: metav1.LabelSelectorOpIn,
												Values:   []string{"m5.large", "m5.xlarge"},
											},
											{
												Key:      "environment",
												Operator: metav1.LabelSelectorOpNotIn,
												Values:   []string{"dev"},
											},
										},
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				loadAffinity: []corev1.NodeSelectorTerm{
					{
						MatchExpressions: []corev1.NodeSelectorRequirement{
							{
								Key:      "disk-type",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"ssd", "nvme"},
							},
							{
								Key:      "gpu",
								Operator: corev1.NodeSelectorOpDoesNotExist,
							},
							{
								Key:      "zone",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"east"},
							},
						},
					},
					{
						MatchExpressions: []corev1.NodeSelectorRequirement{
							{
								Key:      "environment",
								Operator: corev1.NodeSelectorOpNotIn,
								Values:   []string{"dev"},
							},
							{
								Key:      "instance-type",
								Operator: corev1.NodeSelectorOpIn,
								Values:   []string{"m5.large", "m5.xlarge"},
							},
						},
					},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with aws plugin, Velero Deployment is built with aws plugin",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{pluginContainer(common.VeleroPluginForAWS, common.AWSPluginImage)},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with legacy aws plugin, Velero Deployment is built with legacy aws plugin",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginLegacyAWS,
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{pluginContainer(common.VeleroPluginForLegacyAWS, common.LegacyAWSPluginImage)},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with aws and kubevirt plugin, Velero Deployment is built with aws and kubevirt plugin",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
								oadpv1alpha1.DefaultPluginKubeVirt,
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{
					pluginContainer(common.VeleroPluginForAWS, common.AWSPluginImage),
					pluginContainer(common.KubeVirtPlugin, common.KubeVirtPluginImage),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with aws and hypershift plugin, Velero Deployment is built with aws and hypershift plugin",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
								oadpv1alpha1.DefaultPluginHypershift,
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{
					pluginContainer(common.VeleroPluginForAWS, common.AWSPluginImage),
					pluginContainer(common.HypershiftPlugin, common.HypershiftPluginImage),
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with aws plugin from CloudStorage, Velero Deployment is built with aws plugin",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
							},
						},
					},
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							CloudStorage: &oadpv1alpha1.CloudStorageLocation{
								CloudStorageRef: corev1.LocalObjectReference{
									Name: "bucket-123",
								},
								Config: nil,
								Credential: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: "cloud-credentials",
									},
									Key: "creds",
								},
								Default:          false,
								BackupSyncPeriod: &metav1.Duration{},
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&oadpv1alpha1.CloudStorage{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "bucket-123",
						Namespace: testNamespaceName,
					},
					Spec: oadpv1alpha1.CloudStorageSpec{
						EnableSharedConfig: ptr.To(true),
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{pluginContainer(common.VeleroPluginForAWS, common.AWSPluginImage)},
				volumes:        []corev1.Volume{},
				volumeMounts:   []corev1.VolumeMount{},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with aws plugin and BSL, Velero Deployment is built with aws plugin",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
							},
						},
					},
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: AWSProvider,
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										Bucket: "aws-bucket",
									},
								},
								Config: map[string]string{
									Region:                "aws-region",
									S3URL:                 "https://sr-url-aws-domain.com",
									InsecureSkipTLSVerify: "false",
								},
								Credential: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: "cloud-credentials",
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				initContainers: []corev1.Container{pluginContainer(common.VeleroPluginForAWS, common.AWSPluginImage)},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with PodDNS Policy/Config, Velero Deployment is built with DNS Policy/Config",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					PodDnsPolicy: "None",
					PodDnsConfig: corev1.PodDNSConfig{
						Nameservers: []string{"1.1.1.1", "8.8.8.8"},
						Options: []corev1.PodDNSConfigOption{
							{Name: "ndots", Value: ptr.To("2")},
							{Name: "edns0"},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				dnsPolicy: corev1.DNSNone,
				dnsConfig: &corev1.PodDNSConfig{
					Nameservers: []string{"1.1.1.1", "8.8.8.8"},
					Options: []corev1.PodDNSConfigOption{
						{Name: "ndots", Value: ptr.To("2")},
						{Name: "edns0"},
					},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with hostAliases, Velero Deployment is built with hostAliases",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								HostAliases: []corev1.HostAlias{
									{IP: "10.0.0.10", Hostnames: []string{"s3.example.com", "s3-alt.example.com"}},
									{IP: "fd00::10", Hostnames: []string{"s3-v6.example.com"}},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				hostAliases: []corev1.HostAlias{
					{IP: "10.0.0.10", Hostnames: []string{"s3.example.com", "s3-alt.example.com"}},
					{IP: "fd00::10", Hostnames: []string{"s3-v6.example.com"}},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with hostAliases and PodDNS Policy/Config, Velero Deployment is built with both",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								HostAliases: []corev1.HostAlias{
									{IP: "10.0.0.10", Hostnames: []string{"s3.example.com"}},
								},
							},
						},
					},
					PodDnsPolicy: "None",
					PodDnsConfig: corev1.PodDNSConfig{
						Nameservers: []string{"172.30.0.10"},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				hostAliases: []corev1.HostAlias{
					{IP: "10.0.0.10", Hostnames: []string{"s3.example.com"}},
				},
				dnsPolicy: corev1.DNSNone,
				dnsConfig: &corev1.PodDNSConfig{
					Nameservers: []string{"172.30.0.10"},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR without hostAliases, hostAliases patched directly on the Velero Deployment are removed",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{},
						},
					},
				},
			),
			veleroDeployment: func() *appsv1.Deployment {
				deployment := testVeleroDeployment.DeepCopy()
				deployment.Spec.Template.Spec.HostAliases = []corev1.HostAlias{
					{IP: "10.0.0.99", Hostnames: []string{"stale.example.com"}},
				}
				return deployment
			}(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with hostAliases, hostAliases patched directly on the Velero Deployment are replaced",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							PodConfig: &oadpv1alpha1.PodConfig{
								HostAliases: []corev1.HostAlias{
									{IP: "10.0.0.10", Hostnames: []string{"s3.example.com"}},
								},
							},
						},
					},
				},
			),
			veleroDeployment: func() *appsv1.Deployment {
				deployment := testVeleroDeployment.DeepCopy()
				deployment.Spec.Template.Spec.HostAliases = []corev1.HostAlias{
					{IP: "10.0.0.99", Hostnames: []string{"stale.example.com"}},
				}
				return deployment
			}(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				hostAliases: []corev1.HostAlias{
					{IP: "10.0.0.10", Hostnames: []string{"s3.example.com"}},
				},
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with metrics address, Velero Deployment is built with metrics address",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							Args: &oadpv1alpha1.VeleroServerArgs{
								ServerFlags: oadpv1alpha1.ServerFlags{
									MetricsAddress: fmt.Sprintf(":%v", argsMetricsPortTest),
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				metricsPort: argsMetricsPortTest,
				args: []string{
					fmt.Sprintf("--metrics-address=:%v", argsMetricsPortTest),
					"--fs-backup-timeout=4h0m0s",
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with restore resource priorities, Velero Deployment is built with restore resource priorities",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							Args: &oadpv1alpha1.VeleroServerArgs{
								ServerFlags: oadpv1alpha1.ServerFlags{
									RestoreResourcePriorities: "securitycontextconstraints,test",
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--fs-backup-timeout=4h0m0s",
					"--restore-resource-priorities=securitycontextconstraints,test",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero time fields, Velero Deployment is built with time fields args",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							Args: &oadpv1alpha1.VeleroServerArgs{
								ServerFlags: oadpv1alpha1.ServerFlags{
									BackupSyncPeriod:            ptr.To(time.Duration(1)),
									PodVolumeOperationTimeout:   ptr.To(time.Duration(1)),
									ResourceTerminatingTimeout:  ptr.To(time.Duration(1)),
									DefaultBackupTTL:            ptr.To(time.Duration(1)),
									StoreValidationFrequency:    ptr.To(time.Duration(1)),
									ItemOperationSyncFrequency:  ptr.To(time.Duration(1)),
									RepoMaintenanceFrequency:    ptr.To(time.Duration(1)),
									GarbageCollectionFrequency:  ptr.To(time.Duration(1)),
									DefaultItemOperationTimeout: ptr.To(time.Duration(1)),
									ResourceTimeout:             ptr.To(time.Duration(1)),
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--backup-sync-period=1ns",
					"--default-backup-ttl=1ns",
					"--default-item-operation-timeout=1ns",
					"--resource-timeout=1ns",
					"--default-repo-maintain-frequency=1ns",
					"--garbage-collection-frequency=1ns",
					"--fs-backup-timeout=1ns",
					"--item-operation-sync-frequency=1ns",
					defaultRestoreResourcePriorities,
					"--store-validation-frequency=1ns",
					"--terminating-resource-timeout=1ns",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero burst and qps, Velero Deployment is built with burst and qps args",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ClientBurst: ptr.To(123),
							ClientQPS:   ptr.To(123),
						},
						NodeAgent: &oadpv1alpha1.NodeAgentConfig{
							UploaderType: "kopia",
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--uploader-type=kopia",
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					"--client-burst=123",
					"--client-qps=123",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with Velero Args burst and qps, Velero Deployment is built with burst and qps args",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							ClientBurst: ptr.To(123),
							ClientQPS:   ptr.To(123),
							Args: &oadpv1alpha1.VeleroServerArgs{
								ServerFlags: oadpv1alpha1.ServerFlags{
									ClientBurst: ptr.To(321),
									ClientQPS:   ptr.To("321"),
								},
							},
						},
						NodeAgent: &oadpv1alpha1.NodeAgentConfig{
							UploaderType: "kopia",
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					"--client-burst=321",
					"--client-qps=321",
					"--fs-backup-timeout=4h0m0s",
					defaultRestoreResourcePriorities,
					"--uploader-type=kopia",
					defaultDisableInformerCache,
				},
			}),
		},
		{
			name: "valid DPA CR with BackupImages false, no CA cert env vars should be added",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					BackupImages: ptr.To(false),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: []byte("test-ca-cert"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				// When BackupImages is false, OPENSHIFT_IMAGESTREAM_BACKUP env var is not set
				env: []corev1.EnvVar{
					{Name: common.VeleroScratchDirEnvKey, Value: "/scratch"},
					{
						Name: common.VeleroNamespaceEnvKey,
						ValueFrom: &corev1.EnvVarSource{
							FieldRef: &corev1.ObjectFieldSelector{
								APIVersion: "v1",
								FieldPath:  "metadata.namespace",
							},
						},
					},
					{Name: common.LDLibraryPathEnvKey, Value: "/plugins"},
					// Note: OPENSHIFT_IMAGESTREAM_BACKUP is NOT included when BackupImages is false
				},
			}),
		},
		{
			name: "valid DPA CR with EnableCSISnapshotEarlyFrequentPolling true, adds CSI_SNAPSHOT_EARLY_FREQUENT_POLLING",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							EnableCSISnapshotEarlyFrequentPolling: true,
						},
					},
					BackupImages: ptr.To(false),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: []byte("test-ca-cert"),
									},
								},
							},
						},
					},
				},
			),
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				// When BackupImages is false, OPENSHIFT_IMAGESTREAM_BACKUP env var is not set
				env: []corev1.EnvVar{
					{Name: common.VeleroScratchDirEnvKey, Value: "/scratch"},
					{
						Name: common.VeleroNamespaceEnvKey,
						ValueFrom: &corev1.EnvVarSource{
							FieldRef: &corev1.ObjectFieldSelector{
								APIVersion: "v1",
								FieldPath:  "metadata.namespace",
							},
						},
					},
					{Name: common.LDLibraryPathEnvKey, Value: "/plugins"},
					{Name: "CSI_SNAPSHOT_EARLY_FREQUENT_POLLING", Value: "true"},
				},
			}),
		},
		{
			name: "valid DPA CR with BackupImages true (default), CA cert env vars should be added when CACert exists",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					BackupImages: ptr.To(true),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: awsTestCACert,
									},
								},
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      caBundleConfigMapName,
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						caBundleFileName: string(awsTestCACert),
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				volumes: []corev1.Volume{
					{
						Name: caCertVolumeName,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: caBundleConfigMapName,
								},
							},
						},
					},
				},
				volumeMounts: []corev1.VolumeMount{
					{
						Name:      caCertVolumeName,
						MountPath: caCertMountPath,
						ReadOnly:  true,
					},
				},
				env: append(baseEnvVars, corev1.EnvVar{
					Name:  "AWS_CA_BUNDLE",
					Value: caCertMountPath + "/" + caBundleFileName,
				}),
			}),
		},
		{
			name: "valid DPA CR with multiple BSLs having different CA certificates, should concatenate all certificates",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					BackupImages: ptr.To(true),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: awsTestCACert,
									},
								},
							},
						},
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: dummy2TestCACert,
									},
								},
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      caBundleConfigMapName,
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						caBundleFileName: string(awsTestCACert) + string(dummy2TestCACert),
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				volumes: []corev1.Volume{
					{
						Name: caCertVolumeName,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: caBundleConfigMapName,
								},
							},
						},
					},
				},
				volumeMounts: []corev1.VolumeMount{
					{
						Name:      caCertVolumeName,
						MountPath: caCertMountPath,
						ReadOnly:  true,
					},
				},
				env: append(baseEnvVars, corev1.EnvVar{
					Name:  "AWS_CA_BUNDLE",
					Value: caCertMountPath + "/" + caBundleFileName,
				}),
			}),
		},
		{
			name: "valid DPA CR with duplicate CA certificates in different BSLs, should deduplicate",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					BackupImages: ptr.To(true),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: awsTestCACert,
									},
								},
							},
						},
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: awsTestCACert,
									},
								},
							},
						},
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: dummy2TestCACert,
									},
								},
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      caBundleConfigMapName,
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						// Should contain only unique certificates (awsTestCACert appears twice, gcpTestCACert once)
						caBundleFileName: string(awsTestCACert) + string(dummy2TestCACert),
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				volumes: []corev1.Volume{
					{
						Name: caCertVolumeName,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: caBundleConfigMapName,
								},
							},
						},
					},
				},
				volumeMounts: []corev1.VolumeMount{
					{
						Name:      caCertVolumeName,
						MountPath: caCertMountPath,
						ReadOnly:  true,
					},
				},
				env: append(baseEnvVars, corev1.EnvVar{
					Name:  "AWS_CA_BUNDLE",
					Value: caCertMountPath + "/" + caBundleFileName,
				}),
			}),
		},
		{
			name: "valid DPA CR with CA cert from CloudStorage BSL, should process correctly",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					BackupImages: ptr.To(true),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							CloudStorage: &oadpv1alpha1.CloudStorageLocation{
								CloudStorageRef: corev1.LocalObjectReference{
									Name: "test-cloudstorage",
								},
								CACert: cloudStorageTestCACert,
								Credential: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: "cloud-credentials",
									},
									Key: "creds",
								},
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&oadpv1alpha1.CloudStorage{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-cloudstorage",
						Namespace: testNamespaceName,
					},
					Spec: oadpv1alpha1.CloudStorageSpec{
						Name:     "test-bucket",
						Provider: oadpv1alpha1.AWSBucketProvider,
						CreationSecret: corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "cloud-credentials",
							},
							Key: "creds",
						},
					},
				},
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      caBundleConfigMapName,
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						caBundleFileName: string(cloudStorageTestCACert),
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				volumes: []corev1.Volume{
					{
						Name: caCertVolumeName,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: caBundleConfigMapName,
								},
							},
						},
					},
				},
				volumeMounts: []corev1.VolumeMount{
					{
						Name:      caCertVolumeName,
						MountPath: caCertMountPath,
						ReadOnly:  true,
					},
				},
				env: append(baseEnvVars, corev1.EnvVar{
					Name:  "AWS_CA_BUNDLE",
					Value: caCertMountPath + "/" + caBundleFileName,
				}),
			}),
		},
		{
			name: "valid DPA CR with mixed BSLs (some with CA certs, some without), should only include BSLs with CA certs",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
					BackupImages: ptr.To(true),
					BackupLocations: []oadpv1alpha1.BackupLocation{
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										// No CACert
									},
								},
							},
						},
						{
							Velero: &velerov1.BackupStorageLocationSpec{
								Provider: "aws",
								StorageType: velerov1.StorageType{
									ObjectStorage: &velerov1.ObjectStorageLocation{
										CACert: dummy2TestCACert,
									},
								},
							},
						},
						{
							CloudStorage: &oadpv1alpha1.CloudStorageLocation{
								CloudStorageRef: corev1.LocalObjectReference{
									Name: "test-cloudstorage-mixed",
								},
								CACert: cloudStorageTestCACert,
								Credential: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: "cloud-credentials",
									},
									Key: "creds",
								},
							},
						},
					},
				},
			),
			clientObjects: []client.Object{
				&oadpv1alpha1.CloudStorage{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-cloudstorage-mixed",
						Namespace: testNamespaceName,
					},
					Spec: oadpv1alpha1.CloudStorageSpec{
						Name:     "test-bucket-mixed",
						Provider: oadpv1alpha1.AWSBucketProvider,
						CreationSecret: corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "cloud-credentials",
							},
							Key: "creds",
						},
					},
				},
				&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      caBundleConfigMapName,
						Namespace: testNamespaceName,
					},
					Data: map[string]string{
						caBundleFileName: string(dummy2TestCACert) + string(cloudStorageTestCACert),
					},
				},
			},
			veleroDeployment: testVeleroDeployment.DeepCopy(),
			wantVeleroDeployment: createTestBuiltVeleroDeployment(TestBuiltVeleroDeploymentOptions{
				args: []string{
					defaultFileSystemBackupTimeout,
					defaultRestoreResourcePriorities,
					defaultDisableInformerCache,
				},
				volumes: []corev1.Volume{
					{
						Name: caCertVolumeName,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{
									Name: caBundleConfigMapName,
								},
							},
						},
					},
				},
				volumeMounts: []corev1.VolumeMount{
					{
						Name:      caCertVolumeName,
						MountPath: caCertMountPath,
						ReadOnly:  true,
					},
				},
				env: append(baseEnvVars, corev1.EnvVar{
					Name:  "AWS_CA_BUNDLE",
					Value: caCertMountPath + "/" + caBundleFileName,
				}),
			}),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeClient, err := getFakeClientFromObjects(test.clientObjects...)
			if err != nil {
				t.Errorf("error in creating fake client, likely programmer error")
			}
			r := DataProtectionApplicationReconciler{
				Client:        fakeClient,
				dpa:           test.dpa,
				Scheme:        fakeClient.Scheme(),
				Log:           logr.Discard(),
				Context:       newContextForTest(),
				EventRecorder: record.NewFakeRecorder(10),
			}
			if test.dpa != nil {
				r.NamespacedName = types.NamespacedName{
					Namespace: test.dpa.Namespace,
					Name:      test.dpa.Name,
				}
			}
			oadpclient.SetClient(fakeClient)
			if test.testProxy {
				t.Setenv(proxyEnvKey, proxyEnvValue)
			}
			if err := r.buildVeleroDeployment(test.veleroDeployment); err != nil {
				if test.errorMessage != err.Error() {
					t.Errorf("buildVeleroDeployment() error = %v, errorMessage %v", err, test.errorMessage)
				}
			} else {
				if !reflect.DeepEqual(test.wantVeleroDeployment, test.veleroDeployment) {
					t.Errorf("expected velero deployment diffs.\nDIFF:%v", cmp.Diff(test.wantVeleroDeployment, test.veleroDeployment))
				}
			}
		})
	}
}

func TestDPAReconciler_getVeleroImage(t *testing.T) {
	tests := []struct {
		name       string
		DpaCR      *oadpv1alpha1.DataProtectionApplication
		pluginName string
		wantImage  string
		setEnvVars map[string]string
	}{
		{
			name: "given Velero image override, custom Velero image should be returned",
			DpaCR: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					UnsupportedOverrides: map[oadpv1alpha1.UnsupportedImageKey]string{
						oadpv1alpha1.VeleroImageKey: "test-image",
					},
				},
			},
			pluginName: common.Velero,
			wantImage:  "test-image",
			setEnvVars: make(map[string]string),
		},
		{
			name: "given default DPA CR with no env var, default velero image should be returned",
			DpaCR: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
			},
			pluginName: common.Velero,
			wantImage:  common.VeleroImage,
			setEnvVars: make(map[string]string),
		},
		{
			name: "given default DPA CR with env var set, image should be built via env vars",
			DpaCR: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
			},
			pluginName: common.Velero,
			wantImage:  "quay.io/konveyor/velero:latest",
			setEnvVars: map[string]string{
				"REGISTRY":    "quay.io",
				"PROJECT":     "konveyor",
				"VELERO_REPO": "velero",
				"VELERO_TAG":  "latest",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.setEnvVars {
				t.Setenv(key, value)
			}
			gotImage := getVeleroImage(tt.DpaCR)
			if gotImage != tt.wantImage {
				t.Errorf("Expected plugin image %v did not match %v", tt.wantImage, gotImage)
			}
		})
	}
}
func Test_removeDuplicateValues(t *testing.T) {
	type args struct {
		slice []string
	}
	tests := []struct {
		name string
		args args
		want []string
	}{
		{
			name: "nill slice",
			args: args{slice: nil},
			want: nil,
		},
		{
			name: "empty slice",
			args: args{slice: []string{}},
			want: []string{},
		},
		{
			name: "one item in slice",
			args: args{slice: []string{"yo"}},
			want: []string{"yo"},
		},
		{
			name: "duplicate item in slice",
			args: args{slice: []string{"ice", "ice", "baby"}},
			want: []string{"ice", "baby"},
		},
		{
			name: "maintain order of first appearance in slice",
			args: args{slice: []string{"ice", "ice", "baby", "ice"}},
			want: []string{"ice", "baby"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := common.RemoveDuplicateValues(tt.args.slice); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("removeDuplicateValues() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_validateVeleroPlugins(t *testing.T) {
	tests := []struct {
		name   string
		dpa    *oadpv1alpha1.DataProtectionApplication
		secret *corev1.Secret
	}{
		{
			name: "given valid Velero default plugin, default secret gets mounted as volume mounts",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
							},
						},
					},
				},
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cloud-credentials",
					Namespace: testNamespaceName,
				},
			},
		},
		{
			name: "given valid Velero default plugin that is not a cloud provider, no secrets get mounted",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginOpenShift,
							},
						},
					},
				},
			},
			secret: &corev1.Secret{},
		},
		{
			name: "given valid multiple Velero default plugins, default secrets gets mounted for each plugin if applicable",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
								oadpv1alpha1.DefaultPluginOpenShift,
							},
						},
					},
				},
			},
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cloud-credentials",
					Namespace: testNamespaceName,
				},
			},
		},
		{
			name: "given aws default plugin without bsl, the valid plugin check passes",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDpaName,
					Namespace: testNamespaceName,
				},
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{
							DefaultPlugins: []oadpv1alpha1.DefaultPlugin{
								oadpv1alpha1.DefaultPluginAWS,
							},
						},
					},
				},
			},
			secret: &corev1.Secret{},
		},
	}
	for _, tt := range tests {
		fakeClient, err := getFakeClientFromObjects(tt.dpa, tt.secret)
		if err != nil {
			t.Errorf("error in creating fake client, likely programmer error")
		}
		r := &DataProtectionApplicationReconciler{
			Client:  fakeClient,
			Scheme:  fakeClient.Scheme(),
			Log:     logr.Discard(),
			Context: newContextForTest(),
			NamespacedName: types.NamespacedName{
				Namespace: tt.dpa.Namespace,
				Name:      tt.dpa.Name,
			},
			EventRecorder: record.NewFakeRecorder(10),
			dpa:           tt.dpa,
		}
		t.Run(tt.name, func(t *testing.T) {
			result, err := r.ValidateVeleroPlugins()
			if err != nil {
				t.Errorf("ValidateVeleroPlugins() error = %v", err)
			}
			if !reflect.DeepEqual(result, true) {
				t.Errorf("ValidateVeleroPlugins() = %v, want %v", result, true)
			}
		})
	}
}

func TestDPAReconciler_noDefaultCredentials(t *testing.T) {
	type args struct {
		dpa oadpv1alpha1.DataProtectionApplication
	}
	tests := []struct {
		name    string
		args    args
		want    map[string]bool
		wantErr bool
	}{
		{
			name: "dpa with all plugins but with noDefaultBackupLocation should not require default credentials",
			args: args{
				dpa: oadpv1alpha1.DataProtectionApplication{
					ObjectMeta: metav1.ObjectMeta{
						Name:      testDpaName,
						Namespace: testNamespaceName,
					},
					Spec: oadpv1alpha1.DataProtectionApplicationSpec{
						Configuration: &oadpv1alpha1.ApplicationConfig{
							Velero: &oadpv1alpha1.VeleroConfig{
								DefaultPlugins:          allDefaultPluginsList,
								NoDefaultBackupLocation: true,
							},
						},
					},
				},
			},
			want: map[string]bool{
				"aws":   false,
				"gcp":   false,
				"azure": false,
			},
			wantErr: false,
		},
		{
			name: "dpa no default cloudprovider plugins should not require default credentials",
			args: args{
				dpa: oadpv1alpha1.DataProtectionApplication{
					ObjectMeta: metav1.ObjectMeta{
						Name:      testDpaName,
						Namespace: testNamespaceName,
					},
					Spec: oadpv1alpha1.DataProtectionApplicationSpec{
						Configuration: &oadpv1alpha1.ApplicationConfig{
							Velero: &oadpv1alpha1.VeleroConfig{
								DefaultPlugins:          []oadpv1alpha1.DefaultPlugin{oadpv1alpha1.DefaultPluginOpenShift},
								NoDefaultBackupLocation: true,
							},
						},
					},
				},
			},
			want:    map[string]bool{},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeClient, err := getFakeClientFromObjects(&tt.args.dpa)
			if err != nil {
				t.Errorf("error in creating fake client, likely programmer error")
			}
			r := DataProtectionApplicationReconciler{
				Client: fakeClient,
				dpa:    &tt.args.dpa,
			}
			got, err := r.noDefaultCredentials()
			if (err != nil) != tt.wantErr {
				t.Errorf("DataProtectionApplicationReconciler.noDefaultCredentials() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DataProtectionApplicationReconciler.noDefaultCredentials() got = \n%v, \nwant \n%v", got, tt.want)
			}
		})
	}
}

func TestDPAReconciler_VeleroDebugEnvironment(t *testing.T) {
	tests := []struct {
		name     string
		replicas *int
		wantErr  bool
	}{
		{
			name:     "debug replica override not set",
			replicas: nil,
			wantErr:  false,
		},
		{
			name:     "debug replica override set to 1",
			replicas: ptr.To(1),
			wantErr:  false,
		},
		{
			name:     "debug replica override set to 0",
			replicas: ptr.To(0),
			wantErr:  false,
		},
	}
	for _, tt := range tests {
		if tt.replicas != nil {
			t.Setenv(VeleroReplicaOverride, strconv.Itoa(*tt.replicas))
		}

		dpa := &oadpv1alpha1.DataProtectionApplication{
			ObjectMeta: metav1.ObjectMeta{
				Name:      testDpaName,
				Namespace: testNamespaceName,
			},
			Spec: oadpv1alpha1.DataProtectionApplicationSpec{
				Configuration: &oadpv1alpha1.ApplicationConfig{
					Velero: &oadpv1alpha1.VeleroConfig{
						DefaultPlugins:          allDefaultPluginsList,
						NoDefaultBackupLocation: true,
					},
				},
			},
		}

		deployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      common.Velero,
				Namespace: dpa.Namespace,
			},
		}

		t.Run(tt.name, func(t *testing.T) {
			fakeClient, err := getFakeClientFromObjects(dpa)
			if err != nil {
				t.Errorf("error in creating fake client, likely programmer error")
			}
			r := DataProtectionApplicationReconciler{
				Client: fakeClient,
				dpa:    dpa,
			}
			err = r.buildVeleroDeployment(deployment)
			if (err != nil) != tt.wantErr {
				t.Errorf("DataProtectionApplicationReconciler.VeleroDebugEnvironment error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if deployment.Spec.Replicas == nil {
				t.Error("deployment replicas not set")
				return
			}
			if tt.replicas == nil {
				if *deployment.Spec.Replicas != 1 {
					t.Errorf("unexpected deployment replica count: %d", *deployment.Spec.Replicas)
					return
				}
			} else {
				if *deployment.Spec.Replicas != int32(*tt.replicas) {
					t.Error("debug replica override did not apply")
					return
				}
			}
		})
	}
}

func TestDPAReconciler_buildVeleroDeploymentWithAzureWorkloadIdentity(t *testing.T) {
	tests := []struct {
		name             string
		dpa              *oadpv1alpha1.DataProtectionApplication
		envVars          map[string]string
		wantAzureLabel   bool
		veleroDeployment *appsv1.Deployment
	}{
		{
			name: "Azure STS credentials present - should add workload identity label",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			envVars: map[string]string{
				"CLIENTID":       "test-client-id",
				"TENANTID":       "test-tenant-id",
				"SUBSCRIPTIONID": "test-subscription-id",
			},
			wantAzureLabel:   true,
			veleroDeployment: testVeleroDeployment.DeepCopy(),
		},
		{
			name: "No Azure credentials - should not add workload identity label",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			envVars:          map[string]string{},
			wantAzureLabel:   false,
			veleroDeployment: testVeleroDeployment.DeepCopy(),
		},
		{
			name: "Partial Azure credentials - should not add workload identity label",
			dpa: createTestDpaWith(
				nil,
				oadpv1alpha1.DataProtectionApplicationSpec{
					Configuration: &oadpv1alpha1.ApplicationConfig{
						Velero: &oadpv1alpha1.VeleroConfig{},
					},
				},
			),
			envVars: map[string]string{
				"CLIENTID": "test-client-id",
				"TENANTID": "test-tenant-id",
				// Missing SUBSCRIPTIONID
			},
			wantAzureLabel:   false,
			veleroDeployment: testVeleroDeployment.DeepCopy(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Set environment variables for test
			for key, value := range tt.envVars {
				os.Setenv(key, value)
				defer os.Unsetenv(key)
			}

			// Create reconciler
			r := &DataProtectionApplicationReconciler{
				dpa:     tt.dpa,
				Log:     logr.Discard(),
				Context: newContextForTest(),
				Client:  getFakeClientFromObjectsForTest(t),
			}

			// Build the deployment
			err := r.buildVeleroDeployment(tt.veleroDeployment)
			if err != nil {
				t.Errorf("buildVeleroDeployment() error = %v", err)
				return
			}

			// Check if Azure workload identity label is present
			if tt.wantAzureLabel {
				// Check that Azure workload identity secret reference is added via envFrom
				foundAzureSecretRef := false
				for _, container := range tt.veleroDeployment.Spec.Template.Spec.Containers {
					if container.Name == common.Velero {
						for _, envFrom := range container.EnvFrom {
							if envFrom.SecretRef != nil && envFrom.SecretRef.Name == stsflow.AzureWorkloadIdentitySecretName {
								foundAzureSecretRef = true
								break
							}
						}
						break
					}
				}
				if !foundAzureSecretRef {
					t.Errorf("Expected %s secret reference in envFrom", stsflow.AzureWorkloadIdentitySecretName)
				}

				// Check that Azure environment variables are NOT set directly
				// They should come from the secret referenced in envFrom
				for _, container := range tt.veleroDeployment.Spec.Template.Spec.Containers {
					if container.Name == common.Velero {
						for _, env := range container.Env {
							if env.Name == "AZURE_CLIENT_ID" {
								t.Errorf("AZURE_CLIENT_ID should not be set directly, it should come from the secret")
							}
							if env.Name == "AZURE_FEDERATED_TOKEN_FILE" {
								t.Errorf("AZURE_FEDERATED_TOKEN_FILE should not be set directly, it should come from the secret")
							}
						}
						break
					}
				}
			} else {
			}
		})
	}
}

func TestIsProtectedLabel(t *testing.T) {
	tests := []struct {
		name     string
		key      string
		expected bool
	}{
		{
			name:     "app.kubernetes.io prefix is protected",
			key:      "app.kubernetes.io/name",
			expected: true,
		},
		{
			name:     "app.kubernetes.io/managed-by is protected",
			key:      "app.kubernetes.io/managed-by",
			expected: true,
		},
		{
			name:     "app.kubernetes.io/custom is protected",
			key:      "app.kubernetes.io/custom-label",
			expected: true,
		},
		{
			name:     "openshift.io/oadp is protected",
			key:      oadpv1alpha1.OadpOperatorLabel,
			expected: true,
		},
		{
			name:     "oadp.openshift.io/registry is protected",
			key:      common.RegistryDeploymentLabel,
			expected: true,
		},
		{
			name:     "custom label is not protected",
			key:      "custom-label",
			expected: false,
		},
		{
			name:     "argocd annotation key is not protected",
			key:      "argocd.argoproj.io/sync-options",
			expected: false,
		},
		{
			name:     "team label is not protected",
			key:      "team.example.com/owner",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isProtectedLabel(tt.key)
			if result != tt.expected {
				t.Errorf("isProtectedLabel(%q) = %v, expected %v", tt.key, result, tt.expected)
			}
		})
	}
}

func TestApplyResourceLabels(t *testing.T) {
	tests := []struct {
		name                string
		dpa                 *oadpv1alpha1.DataProtectionApplication
		coreLabels          map[string]string
		annotations         map[string]string
		expectedLabels      map[string]string
		expectedAnnotations map[string]string
	}{
		{
			name: "nil DPA returns core labels",
			dpa:  nil,
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			annotations:         nil,
			expectedLabels:      map[string]string{"app.kubernetes.io/name": "velero"},
			expectedAnnotations: nil,
		},
		{
			name: "nil resourceLabels returns core labels",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: nil,
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			annotations:         nil,
			expectedLabels:      map[string]string{"app.kubernetes.io/name": "velero"},
			expectedAnnotations: nil,
		},
		{
			name: "user labels are merged with core labels",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"custom-label": "custom-value",
						"team":         "backup",
					},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			annotations: nil,
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"custom-label":           "custom-value",
				"team":                   "backup",
			},
			expectedAnnotations: map[string]string{
				managedLabelKeysAnnotation: "custom-label,team",
			},
		},
		{
			name: "protected labels are filtered from user input",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"app.kubernetes.io/name":       "user-override",
						"app.kubernetes.io/managed-by": "user-manager",
						"custom-label":                 "custom-value",
					},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name":       "velero",
				"app.kubernetes.io/managed-by": common.OADPOperator,
			},
			annotations: nil,
			expectedLabels: map[string]string{
				"app.kubernetes.io/name":       "velero",
				"app.kubernetes.io/managed-by": common.OADPOperator,
				"custom-label":                 "custom-value",
			},
			expectedAnnotations: map[string]string{
				managedLabelKeysAnnotation: "custom-label",
			},
		},
		{
			name: "argocd labels are allowed",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"argocd.argoproj.io/sync-options": "ServerSideApply=true",
					},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			annotations: nil,
			expectedLabels: map[string]string{
				"app.kubernetes.io/name":          "velero",
				"argocd.argoproj.io/sync-options": "ServerSideApply=true",
			},
			expectedAnnotations: map[string]string{
				managedLabelKeysAnnotation: "argocd.argoproj.io/sync-options",
			},
		},
		{
			name: "stale labels removed when resourceLabels cleared",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: nil,
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"stale-label":            "old-value",
			},
			annotations: map[string]string{
				managedLabelKeysAnnotation: "stale-label",
			},
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			expectedAnnotations: map[string]string{},
		},
		{
			name: "stale label key removed when key removed from resourceLabels",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"keep-this": "val1",
					},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"keep-this":              "val1",
				"remove-this":            "val2",
			},
			annotations: map[string]string{
				managedLabelKeysAnnotation: "keep-this,remove-this",
			},
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"keep-this":              "val1",
			},
			expectedAnnotations: map[string]string{
				managedLabelKeysAnnotation: "keep-this",
			},
		},
		{
			name: "tracking annotation keys are sorted",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"zebra": "z",
						"alpha": "a",
					},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			annotations: nil,
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"zebra":                  "z",
				"alpha":                  "a",
			},
			expectedAnnotations: map[string]string{
				managedLabelKeysAnnotation: "alpha,zebra",
			},
		},
		{
			name: "protected labels are not tracked",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"app.kubernetes.io/name": "override",
						"custom":                 "value",
					},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			annotations: nil,
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"custom":                 "value",
			},
			expectedAnnotations: map[string]string{
				managedLabelKeysAnnotation: "custom",
			},
		},
		{
			name: "empty resourceLabels behaves like nil",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{},
				},
			},
			coreLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"stale":                  "old",
			},
			annotations: map[string]string{
				managedLabelKeysAnnotation: "stale",
			},
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
			expectedAnnotations: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resultLabels, resultAnnotations := applyResourceLabels(tt.dpa, tt.coreLabels, tt.annotations)
			if !reflect.DeepEqual(resultLabels, tt.expectedLabels) {
				t.Errorf("applyResourceLabels() labels = %v, expected %v", resultLabels, tt.expectedLabels)
			}
			if !reflect.DeepEqual(resultAnnotations, tt.expectedAnnotations) {
				t.Errorf("applyResourceLabels() annotations = %v, expected %v", resultAnnotations, tt.expectedAnnotations)
			}
		})
	}
}

func TestFilterOutResourceLabels(t *testing.T) {
	tests := []struct {
		name           string
		dpa            *oadpv1alpha1.DataProtectionApplication
		labels         map[string]string
		annotations    map[string]string
		expectedLabels map[string]string
	}{
		{
			name: "filters current resourceLabels",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"custom": "value",
					},
				},
			},
			labels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"custom":                 "value",
			},
			annotations: nil,
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
		},
		{
			name: "filters previously tracked stale labels",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: nil,
				},
			},
			labels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"stale":                  "old-value",
			},
			annotations: map[string]string{
				managedLabelKeysAnnotation: "stale",
			},
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
		},
		{
			name:           "nil labels returns nil",
			dpa:            nil,
			labels:         nil,
			annotations:    nil,
			expectedLabels: nil,
		},
		{
			name: "filters both current and previously tracked labels",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceLabels: map[string]string{
						"current": "value",
					},
				},
			},
			labels: map[string]string{
				"app.kubernetes.io/name": "velero",
				"current":                "value",
				"stale":                  "old",
			},
			annotations: map[string]string{
				managedLabelKeysAnnotation: "stale",
			},
			expectedLabels: map[string]string{
				"app.kubernetes.io/name": "velero",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterOutResourceLabels(tt.dpa, tt.labels, tt.annotations)
			if !reflect.DeepEqual(result, tt.expectedLabels) {
				t.Errorf("filterOutResourceLabels() = %v, expected %v", result, tt.expectedLabels)
			}
		})
	}
}

func TestApplyResourceAnnotations(t *testing.T) {
	tests := []struct {
		name                string
		dpa                 *oadpv1alpha1.DataProtectionApplication
		existingAnnotations map[string]string
		expectedAnnotations map[string]string
	}{
		{
			name: "nil DPA returns existing annotations without stale keys",
			dpa:  nil,
			existingAnnotations: map[string]string{
				"existing": "annotation",
			},
			expectedAnnotations: map[string]string{
				"existing": "annotation",
			},
		},
		{
			name: "nil resourceAnnotations returns existing annotations without stale keys",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: nil,
				},
			},
			existingAnnotations: map[string]string{
				"existing": "annotation",
			},
			expectedAnnotations: map[string]string{
				"existing": "annotation",
			},
		},
		{
			name: "user annotations are merged with existing and tracking annotation set",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"custom-annotation": "custom-value",
					},
				},
			},
			existingAnnotations: map[string]string{
				"existing": "annotation",
			},
			expectedAnnotations: map[string]string{
				"existing":                      "annotation",
				"custom-annotation":             "custom-value",
				managedAnnotationKeysAnnotation: "custom-annotation",
			},
		},
		{
			name: "user annotations override existing on conflict",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"existing": "user-value",
					},
				},
			},
			existingAnnotations: map[string]string{
				"existing": "annotation",
			},
			expectedAnnotations: map[string]string{
				"existing":                      "user-value",
				managedAnnotationKeysAnnotation: "existing",
			},
		},
		{
			name: "argocd ignore-resource-updates annotation",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"argocd.argoproj.io/ignore-resource-updates": "true",
					},
				},
			},
			existingAnnotations: map[string]string{
				"prometheus.io/scrape": "true",
			},
			expectedAnnotations: map[string]string{
				"prometheus.io/scrape":                       "true",
				"argocd.argoproj.io/ignore-resource-updates": "true",
				managedAnnotationKeysAnnotation:              "argocd.argoproj.io/ignore-resource-updates",
			},
		},
		{
			name: "nil existing annotations with resourceAnnotations",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"custom": "value",
					},
				},
			},
			existingAnnotations: nil,
			expectedAnnotations: map[string]string{
				"custom":                        "value",
				managedAnnotationKeysAnnotation: "custom",
			},
		},
		{
			name: "stale annotations removed when resourceAnnotations cleared",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: nil,
				},
			},
			existingAnnotations: map[string]string{
				"existing":                      "annotation",
				"stale-from-dpa":                "old-value",
				managedAnnotationKeysAnnotation: "stale-from-dpa",
			},
			expectedAnnotations: map[string]string{
				"existing": "annotation",
			},
		},
		{
			name: "stale annotation key removed when key removed from resourceAnnotations",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"keep-this": "val1",
					},
				},
			},
			existingAnnotations: map[string]string{
				"existing":                      "annotation",
				"keep-this":                     "val1",
				"remove-this":                   "val2",
				managedAnnotationKeysAnnotation: "keep-this,remove-this",
			},
			expectedAnnotations: map[string]string{
				"existing":                      "annotation",
				"keep-this":                     "val1",
				managedAnnotationKeysAnnotation: "keep-this",
			},
		},
		{
			name: "tracking annotation keys are sorted",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"zebra": "z",
						"alpha": "a",
						"beta":  "b",
					},
				},
			},
			existingAnnotations: nil,
			expectedAnnotations: map[string]string{
				"zebra":                         "z",
				"alpha":                         "a",
				"beta":                          "b",
				managedAnnotationKeysAnnotation: "alpha,beta,zebra",
			},
		},
		{
			name: "reserved tracking keys in resourceAnnotations are skipped",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						managedAnnotationKeysAnnotation: "hacker",
						"legit":                         "value",
					},
				},
			},
			existingAnnotations: nil,
			expectedAnnotations: map[string]string{
				"legit":                         "value",
				managedAnnotationKeysAnnotation: "legit",
			},
		},
		{
			name: "empty resourceAnnotations cleans up stale keys",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{},
				},
			},
			existingAnnotations: map[string]string{
				"existing":                      "annotation",
				"stale":                         "old",
				managedAnnotationKeysAnnotation: "stale",
			},
			expectedAnnotations: map[string]string{
				"existing": "annotation",
			},
		},
		{
			name: "idempotent when called twice with same input",
			dpa: &oadpv1alpha1.DataProtectionApplication{
				Spec: oadpv1alpha1.DataProtectionApplicationSpec{
					ResourceAnnotations: map[string]string{
						"custom": "value",
					},
				},
			},
			existingAnnotations: map[string]string{
				"existing":                      "annotation",
				"custom":                        "value",
				managedAnnotationKeysAnnotation: "custom",
			},
			expectedAnnotations: map[string]string{
				"existing":                      "annotation",
				"custom":                        "value",
				managedAnnotationKeysAnnotation: "custom",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := applyResourceAnnotations(tt.dpa, tt.existingAnnotations)
			if !reflect.DeepEqual(result, tt.expectedAnnotations) {
				t.Errorf("applyResourceAnnotations() = %v, expected %v", result, tt.expectedAnnotations)
			}
		})
	}
}

// TestVeleroAffinityMatchExpressionsDeterministicOrder verifies that
// matchExpressions built from a multi-label NodeSelector are always sorted
// by key, preventing non-deterministic Deployment spec changes. See OADP-7541.
func TestVeleroAffinityMatchExpressionsDeterministicOrder(t *testing.T) {
	matchLabels := map[string]string{
		"network":                       "int",
		"node-role.kubernetes.io/infra": "",
	}
	wantKeys := []string{"network", "node-role.kubernetes.io/infra"}

	for i := 0; i < 100; i++ {
		la := &kube.LoadAffinity{
			NodeSelector: metav1.LabelSelector{
				MatchLabels: matchLabels,
			},
		}
		affinity := kube.ToSystemAffinity(la, nil)
		require.NotNil(t, affinity, "iteration %d: affinity should not be nil", i)

		terms := affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
		require.Len(t, terms, 1, "iteration %d: expected 1 NodeSelectorTerm", i)

		common.SortNodeSelectorTerms(terms)

		exprs := terms[0].MatchExpressions
		require.Len(t, exprs, len(wantKeys), "iteration %d: wrong number of matchExpressions", i)

		gotKeys := make([]string, len(exprs))
		for j, expr := range exprs {
			gotKeys[j] = expr.Key
		}
		require.Equal(t, wantKeys, gotKeys,
			"iteration %d: matchExpressions keys not in sorted order", i)
	}
}
