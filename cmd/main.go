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

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	snapshotv1api "github.com/kubernetes-csi/external-snapshotter/client/v6/apis/volumesnapshot/v1"
	configv1 "github.com/openshift/api/config/v1"
	consolev1 "github.com/openshift/api/console/v1"
	routev1 "github.com/openshift/api/route/v1"
	security "github.com/openshift/api/security/v1"
	monitor "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	appsv1 "k8s.io/api/apps/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	"github.com/openshift/oadp-operator/internal/controller"
	pkgclient "github.com/openshift/oadp-operator/pkg/client"
	"github.com/openshift/oadp-operator/pkg/common"
	//+kubebuilder:scaffold:imports
	"github.com/openshift/oadp-operator/pkg/credentials/stsflow"
	"github.com/openshift/oadp-operator/pkg/leaderelection"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

const (

	// CloudCredentials API constants
	CloudCredentialGroupVersion = "cloudcredential.openshift.io/v1"
	CloudCredentialsCRDName     = "credentialsrequests"

	// Pod security admission (PSA) labels
	psaLabelPrefix = "pod-security.kubernetes.io/"
	enforceLabel   = psaLabelPrefix + "enforce"
	auditLabel     = psaLabelPrefix + "audit"
	warnLabel      = psaLabelPrefix + "warn"

	privileged = "privileged"

	// CRD availability wait configuration for IBU (Image-Based Upgrade) scenarios.
	// During IBU on SNO clusters, the node reboots into a new OS image and OpenShift
	// CRDs may not be immediately available while the API server initializes.
	// See: https://issues.redhat.com/browse/OADP-7419
	crdWaitInterval = 10 * time.Second
	crdWaitTimeout  = 10 * time.Minute
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(oadpv1alpha1.AddToScheme(scheme))
	//+kubebuilder:scaffold:scheme
}

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", false,
		"If set the metrics endpoint is served securely")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	kubeconf := ctrl.GetConfigOrDie()
	pkgclient.SetKubeconf(kubeconf)
	// Get LeaderElection configs
	leConfig := leaderelection.GetLeaderElectionConfig(kubeconf, enableLeaderElection)

	operatorNamespace, allNamespaces, err := getOperatorNamespace()
	if err != nil {
		setupLog.Error(err, "unable to determine the operator namespace and install mode")
	}
	setupLog.Info("resolved operator namespace and install mode",
		"operatorNamespace", operatorNamespace, "allNamespaces", allNamespaces)
	if allNamespaces {
		setupLog.Info("AllNamespaces mode: DPA reconciliation is restricted to namespaces listed in the allowlist ConfigMap; only the operator namespace is allowed when the ConfigMap is absent",
			"configMap", fmt.Sprintf("%s/%s", operatorNamespace, common.DPANamespaceAllowlistConfigMapName))
	}

	clientset, err := kubernetes.NewForConfig(kubeconf)
	if err != nil {
		setupLog.Error(err, "problem getting client")
		os.Exit(1)
	}

	// setting privileged pod security labels to operator ns
	err = addPodSecurityPrivilegedLabels(operatorNamespace, clientset)
	if err != nil {
		setupLog.Error(err, "error setting privileged pod security labels to operator namespace")
		os.Exit(1)
	}

	// Create Secret and wait for STS cred to exists
	if _, err := stsflow.STSStandardizedFlow(); err != nil {
		setupLog.Error(err, "error setting up STS Standardized Flow")
		os.Exit(1)
	}

	// Wait for required OpenShift CRDs before starting the manager.
	// During IBU (Image-Based Upgrade) on SNO clusters, the node reboots and external
	// OpenShift operators may not have registered their CRDs yet. Without this wait,
	// the controller crashes trying to watch Route/SCC resources that don't exist.
	// See: https://issues.redhat.com/browse/OADP-7419
	if err := waitForRequiredCRDs(context.Background(), kubeconf); err != nil {
		setupLog.Error(err, "failed waiting for required CRDs")
		os.Exit(1)
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancelation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	tlsOpts := []func(*tls.Config){}
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: tlsOpts,
	})

	managerOptions := ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress:   metricsAddr,
			SecureServing: secureMetrics,
			TLSOpts:       tlsOpts,
		},
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		// Enable leader election only if requested via flag AND not disabled by config.
		// On SNO clusters, leConfig.Disable is set to true to avoid leader election
		// overhead and delays during IBU. See: https://issues.redhat.com/browse/OADP-7419
		LeaderElection:   enableLeaderElection && !leConfig.Disable,
		LeaseDuration:    &leConfig.LeaseDuration.Duration,
		RenewDeadline:    &leConfig.RenewDeadline.Duration,
		RetryPeriod:      &leConfig.RetryPeriod.Duration,
		LeaderElectionID: "oadp.openshift.io",
		// LeaderElectionReleaseOnCancel ensures the leader lease is released when the
		// controller crashes or shuts down. Without this, on SNO clusters with 270s lease
		// duration, a crashed controller would block the new instance from acquiring
		// leadership for ~4.5 minutes. See: https://issues.redhat.com/browse/OADP-7419
		LeaderElectionReleaseOnCancel: true,
	}
	if !allNamespaces && operatorNamespace != "" {
		// OwnNamespace mode keeps the pre-AllNamespaces behavior: the manager
		// only watches the operator's namespace. AllNamespaces mode leaves the
		// cache cluster-wide and restricts DPA reconciliation through the
		// namespace allowlist ConfigMap instead.
		managerOptions.Cache = cache.Options{
			DefaultNamespaces: map[string]cache.Config{
				operatorNamespace: {},
			},
		}
	}

	mgr, err := ctrl.NewManager(kubeconf, managerOptions)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	// Setup scheme for OCP resources
	if err := monitor.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add OpenShift monitoring APIs to scheme")
		os.Exit(1)
	}

	if err := security.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add OpenShift security APIs to scheme")
		os.Exit(1)
	}

	if err := routev1.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add OpenShift route API to scheme")
		os.Exit(1)
	}

	if err := consolev1.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add OpenShift console API to scheme")
		os.Exit(1)
	}

	if err := velerov1.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add Velero APIs to scheme")
		os.Exit(1)
	}

	if err := appsv1.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add Kubernetes APIs to scheme")
		os.Exit(1)
	}

	if err := apiextensionsv1.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add Kubernetes API extensions to scheme")
		os.Exit(1)
	}

	if err := configv1.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add OpenShift configuration API to scheme")
		os.Exit(1)
	}

	if err := snapshotv1api.AddToScheme(mgr.GetScheme()); err != nil {
		setupLog.Error(err, "unable to add snapshot API to scheme")
	}

	uncachedClientScheme := runtime.NewScheme()
	utilruntime.Must(oadpv1alpha1.AddToScheme(uncachedClientScheme))
	utilruntime.Must(appsv1.AddToScheme(uncachedClientScheme))
	utilruntime.Must(snapshotv1api.AddToScheme(uncachedClientScheme))
	utilruntime.Must(rbacv1.AddToScheme(uncachedClientScheme))
	uncachedClient, err := client.New(kubeconf, client.Options{
		Scheme: uncachedClientScheme,
	})
	if err != nil {
		setupLog.Error(err, "unable to create Kubernetes client")
		os.Exit(1)
	}

	if err = (&controller.DataProtectionApplicationReconciler{
		Client:            mgr.GetClient(),
		Scheme:            mgr.GetScheme(),
		EventRecorder:     mgr.GetEventRecorderFor("DPA-controller"),
		ClusterWideClient: uncachedClient,
		OperatorNamespace: operatorNamespace,
		AllNamespaces:     allNamespaces,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "DataProtectionApplication")
		os.Exit(1)
	}

	if err = (&controller.CloudStorageReconciler{
		Client:        mgr.GetClient(),
		Scheme:        mgr.GetScheme(),
		EventRecorder: mgr.GetEventRecorderFor("CloudStorage-controller"),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "CloudStorage")
		os.Exit(1)
	}

	if err = (&controller.DataProtectionTestReconciler{
		Client:            mgr.GetClient(),
		Scheme:            mgr.GetScheme(),
		EventRecorder:     mgr.GetEventRecorderFor("DPT-controller"),
		ClusterWideClient: uncachedClient,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "DataProtectionTest")
		os.Exit(1)
	}
	//+kubebuilder:scaffold:builder

	// Add CLI/VMDP download setup runnables.
	// Skip when namespace-scoped mode is off or the ConsoleCLIDownload CRD
	// is absent (clusters without Console capability, e.g. SNO).
	if operatorNamespace == "" {
		setupLog.Info("Skipping CLI and VMDP download setup - operator namespace not set")
	} else if available, err := controller.IsConsoleCRDAvailable(mgr.GetRESTMapper(), setupLog); !available {
		if err != nil {
			setupLog.Error(err, "unable to check ConsoleCLIDownload CRD availability, skipping CLI/VMDP download setup")
		}
	} else {
		if err := mgr.Add(&controller.CLIDownloadSetup{
			Client:            mgr.GetClient(),
			Namespace:         operatorNamespace,
			OperatorName:      "openshift-adp-controller-manager",
			OperatorNamespace: operatorNamespace,
		}); err != nil {
			setupLog.Error(err, "unable to add CLI download setup")
			os.Exit(1)
		}
		if err := mgr.Add(&controller.VMDPDownloadSetup{
			Client:            mgr.GetClient(),
			Namespace:         operatorNamespace,
			OperatorName:      "openshift-adp-controller-manager",
			OperatorNamespace: operatorNamespace,
		}); err != nil {
			setupLog.Error(err, "unable to add VMDP download setup")
			os.Exit(1)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// getOperatorNamespace returns the operator's own namespace: where the operator
// pod runs, used for the operator's own-namespace setup (PSA labeling, CLI and
// VMDP download assets) and for the DPA namespace allowlist ConfigMap. It also
// reports whether the operator is installed in AllNamespaces mode.
//
// In OwnNamespace install mode, WATCH_NAMESPACE is set to the operator's
// namespace by OLM. In AllNamespaces install mode, OLM sets WATCH_NAMESPACE to
// "" (its all-namespaces signal); the operator's own namespace then comes from
// OPERATOR_NAMESPACE, which is always the pod's namespace via the Kubernetes
// downward API.
func getOperatorNamespace() (string, bool, error) {
	watchNamespace, found := os.LookupEnv("WATCH_NAMESPACE")
	if !found {
		return "", false, fmt.Errorf("WATCH_NAMESPACE must be set")
	}
	if watchNamespace != "" {
		return watchNamespace, false, nil
	}

	operatorNamespace, found := os.LookupEnv("OPERATOR_NAMESPACE")
	if !found || operatorNamespace == "" {
		return "", true, fmt.Errorf("WATCH_NAMESPACE is empty (AllNamespaces mode) and OPERATOR_NAMESPACE is not set")
	}
	return operatorNamespace, true, nil
}

// setting Pod security admission (PSA) labels to privileged in OADP operator namespace
func addPodSecurityPrivilegedLabels(watchNamespaceName string, clientset kubernetes.Interface) error {
	setupLog.Info("patching operator namespace with Pod security admission (PSA) labels to privileged")

	if len(watchNamespaceName) == 0 {
		return fmt.Errorf("cannot patch operator namespace with PSA labels to privileged, watchNamespaceName is empty")
	}

	nsPatch, err := json.Marshal(map[string]interface{}{
		"metadata": map[string]interface{}{
			"labels": map[string]string{
				enforceLabel: privileged,
				auditLabel:   privileged,
				warnLabel:    privileged,
			},
		},
	})
	if err != nil {
		setupLog.Error(err, "problem marshalling patches")
		return err
	}
	_, err = clientset.CoreV1().Namespaces().Patch(context.TODO(), watchNamespaceName, types.StrategicMergePatchType, nsPatch, metav1.PatchOptions{})
	if err != nil {
		setupLog.Error(err, "problem patching operator namespace with PSA labels to privileged")
		return err
	}
	return nil
}

func DoesCRDExist(CRDGroupVersion, CRDName string, kubeconf *rest.Config) (bool, error) {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(kubeconf)
	if err != nil {
		return false, err
	}

	resources, err := discoveryClient.ServerPreferredResources()
	if err != nil {
		return false, err
	}
	discoveryResult := false
	for _, resource := range resources {
		if resource.GroupVersion == CRDGroupVersion {
			for _, crd := range resource.APIResources {
				if crd.Name == CRDName {
					discoveryResult = true
					break
				}
			}
		}
	}
	return discoveryResult, nil
}

// requiredCRD represents a CRD that must be available before the controller can start.
type requiredCRD struct {
	groupVersion string
	resourceName string
}

// getRequiredCRDs returns the list of CRDs that must be available before the OADP
// controller can start.
//
// Why only Route and SecurityContextConstraints?
//
// The DPA controller watches several resource types via Owns() calls:
//   - Core K8s resources (Deployment, Service, ConfigMap, etc.) - always available
//   - OADP CRDs (DPA, CloudStorage) - installed by OLM before operator starts
//   - Velero CRDs (BSL, VSL) - part of OADP CSV bundle, OLM guarantees availability
//   - OpenShift CRDs (Route, SCC) - registered by OTHER OpenShift operators
//
// Route and SCC are the only CRDs that are:
//  1. Required by the DPA controller (via Owns() in SetupWithManager)
//  2. NOT installed by OADP itself
//  3. Registered by external OpenShift operators (openshift-apiserver, authentication-operator)
//
// During Image-Based Upgrade (IBU) on SNO clusters, the node reboots and these
// external operators may not have registered their CRDs yet when OADP starts.
// This causes cache sync failures and controller crashes.
//
// See: https://issues.redhat.com/browse/OADP-7419
func getRequiredCRDs() []requiredCRD {
	return []requiredCRD{
		{groupVersion: "route.openshift.io/v1", resourceName: "routes"},
		{groupVersion: "security.openshift.io/v1", resourceName: "securitycontextconstraints"},
	}
}

// waitForRequiredCRDs waits for external OpenShift CRDs to be registered before
// starting the controller.
//
// Context: During Image-Based Upgrade (IBU) on Single Node OpenShift (SNO) clusters,
// the node reboots into a new OS image. The kube-apiserver starts before OpenShift
// operators have registered their CRDs (Route, SecurityContextConstraints).
//
// Without this wait, the controller attempts to create informers for these CRDs,
// fails with "no matches for kind", and crashes after the cache sync timeout (2 min).
// Combined with the SNO leader lease duration (270s), this causes an ~8 minute delay
// before the DPA can reconcile.
//
// By explicitly waiting for CRDs via the discovery API, we avoid the crash entirely
// and allow the controller to start as soon as the CRDs are available.
//
// See: https://issues.redhat.com/browse/OADP-7419
func waitForRequiredCRDs(ctx context.Context, kubeconf *rest.Config) error {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(kubeconf)
	if err != nil {
		return fmt.Errorf("failed to create discovery client: %w", err)
	}
	return waitForRequiredCRDsWithClient(ctx, discoveryClient)
}

// waitForRequiredCRDsWithClient is the internal implementation that accepts a
// discovery client directly. This allows for easier unit testing with mock clients.
func waitForRequiredCRDsWithClient(ctx context.Context, discoveryClient discovery.DiscoveryInterface) error {
	requiredCRDs := getRequiredCRDs()

	setupLog.Info("Waiting for required OpenShift CRDs to be available",
		"crds", requiredCRDs,
		"timeout", crdWaitTimeout.String())

	// Use a shorter interval for testing (context deadline will control actual timeout)
	interval := crdWaitInterval
	timeout := crdWaitTimeout

	// If context has a deadline shorter than our default timeout, use that
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < timeout {
			timeout = remaining
		}
		// Use shorter interval for short timeouts (testing)
		if remaining < 1*time.Second {
			interval = 10 * time.Millisecond
		}
	}

	return wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		for _, crd := range requiredCRDs {
			if !isCRDAvailable(discoveryClient, crd.groupVersion, crd.resourceName) {
				setupLog.Info("Waiting for CRD to be registered",
					"groupVersion", crd.groupVersion,
					"resource", crd.resourceName)
				return false, nil
			}
		}
		setupLog.Info("All required CRDs are available, proceeding with controller startup")
		return true, nil
	})
}

// isCRDAvailable checks if a specific CRD is registered with the API server
// by querying the discovery API for the given group version and resource name.
// Returns true if the CRD is available, false otherwise (including on errors).
func isCRDAvailable(discoveryClient discovery.DiscoveryInterface, groupVersion, resourceName string) bool {
	resourceList, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
	if err != nil {
		// If the group version doesn't exist, the CRD is not available
		return false
	}

	for _, resource := range resourceList.APIResources {
		if resource.Name == resourceName {
			return true
		}
	}
	return false
}
