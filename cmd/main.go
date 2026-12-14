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
	tlspkg "github.com/openshift/controller-runtime-common/pkg/tls"
	libgocrypto "github.com/openshift/library-go/pkg/crypto"
	monitor "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	velerov1 "github.com/velero-io/velero/pkg/apis/velero/v1"
	appsv1 "k8s.io/api/apps/v1"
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
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	"github.com/openshift/oadp-operator/internal/controller"
	pkgclient "github.com/openshift/oadp-operator/pkg/client"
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
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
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

	watchNamespace, err := getWatchNamespace()
	if err != nil {
		setupLog.Error(err, "unable to get WatchNamespace, "+
			"the manager will watch and manage resources in all namespaces")
	}

	clientset, err := kubernetes.NewForConfig(kubeconf)
	if err != nil {
		setupLog.Error(err, "problem getting client")
		os.Exit(1)
	}

	// setting privileged pod security labels to operator ns
	err = addPodSecurityPrivilegedLabels(watchNamespace, clientset)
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

	// Establish a cancelable context tied to OS signals. The TLS profile watcher
	// cancels it when the cluster TLS profile changes, so the manager shuts down
	// and the pod restarts with the new configuration.
	ctx, cancel := context.WithCancel(ctrl.SetupSignalHandler())
	defer cancel()

	// Fetch the cluster-wide TLS security profile (APIServer config) and build a
	// tls.Config option that enforces its minimum TLS version, cipher suites, and
	// groups (curve preferences, including ML-KEM X25519MLKEM768) on every TLS
	// server the operator runs.
	bootstrapScheme := runtime.NewScheme()
	utilruntime.Must(configv1.AddToScheme(bootstrapScheme))
	bootstrapClient, err := client.New(kubeconf, client.Options{Scheme: bootstrapScheme})
	if err != nil {
		setupLog.Error(err, "unable to create bootstrap client for TLS profile")
		os.Exit(1)
	}
	profileTLSOpt, tlsProfileSpec, err := resolveClusterTLSProfile(ctx, bootstrapClient)
	if err != nil {
		setupLog.Error(err, "unable to resolve cluster TLS profile")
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

	// profileTLSOpt applies the cluster TLS profile first; disableHTTP2 then sets
	// NextProtos (ALPN), which the profile does not manage.
	tlsOpts := []func(*tls.Config){profileTLSOpt}
	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: tlsOpts,
	})

	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}
	if secureMetrics {
		// Protect the metrics endpoint with authn/authz via controller-runtime's
		// built-in filter (SubjectAccessReview-based), replacing the previous
		// kube-rbac-proxy sidecar.
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
		// Serve metrics with the OpenShift service-serving certificate (mounted
		// from the service-ca-generated secret) when present, so scrapers can
		// verify the endpoint instead of trusting a self-signed cert. Fall back to
		// controller-runtime's self-signed cert if the mount is absent (e.g. the
		// secret has not been provisioned yet, or off-cluster runs).
		const metricsCertDir = "/etc/metrics-tls"
		if _, statErr := os.Stat(metricsCertDir + "/tls.crt"); statErr == nil {
			metricsServerOptions.CertDir = metricsCertDir
			metricsServerOptions.CertName = "tls.crt"
			metricsServerOptions.KeyName = "tls.key"
		} else {
			setupLog.Info("metrics serving certificate not found; using a self-signed cert",
				"certDir", metricsCertDir)
		}
	}

	mgr, err := ctrl.NewManager(kubeconf, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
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
		Cache: cache.Options{
			DefaultNamespaces: map[string]cache.Config{
				watchNamespace: {},
			},
		},
	})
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
	// configv1 lets the cluster-wide client read the cluster-scoped APIServer
	// resource when resolving the TLS profile to pass down to operands.
	utilruntime.Must(configv1.AddToScheme(uncachedClientScheme))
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
		ClusterTLSProfile: tlsProfileSpec,
		OperatorNamespace: watchNamespace,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "DataProtectionApplication")
		os.Exit(1)
	}

	if err = (&controller.CloudStorageReconciler{
		Client:            mgr.GetClient(),
		Scheme:            mgr.GetScheme(),
		EventRecorder:     mgr.GetEventRecorderFor("CloudStorage-controller"),
		OperatorNamespace: watchNamespace,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "CloudStorage")
		os.Exit(1)
	}

	if err = (&controller.DataProtectionTestReconciler{
		Client:            mgr.GetClient(),
		Scheme:            mgr.GetScheme(),
		EventRecorder:     mgr.GetEventRecorderFor("DPT-controller"),
		ClusterWideClient: uncachedClient,
		OperatorNamespace: watchNamespace,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "DataProtectionTest")
		os.Exit(1)
	}
	//+kubebuilder:scaffold:builder

	// Watch the cluster TLS security profile and shut the manager down (via the
	// cancelable context) when it changes, so the pod restarts and all TLS servers
	// pick up the new profile.
	if err = (&tlspkg.SecurityProfileWatcher{
		Client:                mgr.GetClient(),
		InitialTLSProfileSpec: tlsProfileSpec,
		OnProfileChange: func(_ context.Context, _, _ configv1.TLSProfileSpec) {
			setupLog.Info("cluster TLS profile changed, shutting down to reload")
			cancel()
		},
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to set up TLS profile watcher")
		os.Exit(1)
	}

	// Add CLI/VMDP download setup runnables.
	// Skip when namespace-scoped mode is off or the ConsoleCLIDownload CRD
	// is absent (clusters without Console capability, e.g. SNO).
	if watchNamespace == "" {
		setupLog.Info("Skipping CLI and VMDP download setup - watchNamespace not set")
	} else if available, err := controller.IsConsoleCRDAvailable(mgr.GetRESTMapper(), setupLog); !available {
		if err != nil {
			setupLog.Error(err, "unable to check ConsoleCLIDownload CRD availability, skipping CLI/VMDP download setup")
		}
	} else {
		if err := mgr.Add(&controller.CLIDownloadSetup{
			Client:            mgr.GetClient(),
			Namespace:         watchNamespace,
			OperatorName:      "openshift-adp-controller-manager",
			OperatorNamespace: watchNamespace,
		}); err != nil {
			setupLog.Error(err, "unable to add CLI download setup")
			os.Exit(1)
		}
		if err := mgr.Add(&controller.VMDPDownloadSetup{
			Client:            mgr.GetClient(),
			Namespace:         watchNamespace,
			OperatorName:      "openshift-adp-controller-manager",
			OperatorNamespace: watchNamespace,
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
	if err := mgr.Start(ctx); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

// resolveClusterTLSProfile fetches the cluster-wide TLS security profile from the
// APIServer config and builds a tls.Config option that enforces its minimum TLS
// version, cipher suites, and groups (curve preferences, including the
// post-quantum X25519MLKEM768 hybrid). When the profile cannot be read it falls
// back to the Intermediate profile. It returns the option (for TLSOpts) and the
// resolved profile spec (for the change watcher).
func resolveClusterTLSProfile(ctx context.Context, c client.Client) (func(*tls.Config), configv1.TLSProfileSpec, error) {
	profileSpec, err := tlspkg.FetchAPIServerTLSProfile(ctx, c)
	if err != nil {
		setupLog.Error(err, "unable to fetch APIServer TLS profile, falling back to Intermediate")
		profileSpec = *configv1.TLSProfiles[configv1.TLSProfileIntermediateType]
	}
	// Validate the minimum TLS version string before building the config:
	// NewTLSConfigFromProfile parses it with TLSVersionOrDie, which panics on an
	// unrecognized value. Fail closed with a clear error instead of panicking.
	if _, err := libgocrypto.TLSVersion(string(profileSpec.MinTLSVersion)); err != nil {
		return nil, profileSpec, fmt.Errorf("build TLS config from cluster profile: %w", err)
	}
	tlsOpt, unsupported := tlspkg.NewTLSConfigFromProfile(profileSpec)
	if len(unsupported) > 0 {
		setupLog.Info("cluster TLS profile contains entries unsupported by Go; they will be ignored", "unsupported", unsupported)
	}

	// Guard against a profile whose cipher names are all unrecognized by Go: that
	// would leave CipherSuites empty and let Go fall back to its built-in default
	// ciphers, potentially negotiating ciphers the profile did not approve. This
	// only applies below TLS 1.3 (TLS 1.3 cipher suites are fixed and not
	// configurable). Fail closed rather than silently serving default ciphers.
	probe := &tls.Config{}
	tlsOpt(probe)
	if probe.MinVersion < tls.VersionTLS13 && len(profileSpec.Ciphers) > 0 && len(probe.CipherSuites) == 0 {
		return nil, profileSpec, fmt.Errorf("cluster TLS profile lists ciphers but none are supported by Go; refusing to fall back to default ciphers (unsupported: %v)", unsupported)
	}

	// Same fail-closed guard for groups: if the profile lists groups but none map
	// to a Go curve, CurvePreferences stays unset and Go falls back to its default
	// groups, potentially negotiating curves the profile did not approve.
	if len(profileSpec.Groups) > 0 && len(probe.CurvePreferences) == 0 {
		return nil, profileSpec, fmt.Errorf("cluster TLS profile lists groups but none are supported by Go; refusing to fall back to default groups (unsupported: %v)", unsupported)
	}

	return tlsOpt, profileSpec, nil
}

// getWatchNamespace returns the Namespace the operator should be watching for changes
func getWatchNamespace() (string, error) {
	// WatchNamespaceEnvVar is the constant for env variable WATCH_NAMESPACE
	// which specifies the Namespace to watch.
	// An empty value means the operator is running with cluster scope.
	var watchNamespaceEnvVar = "WATCH_NAMESPACE"

	ns, found := os.LookupEnv(watchNamespaceEnvVar)
	if !found {
		return "", fmt.Errorf("%s must be set", watchNamespaceEnvVar)
	}
	return ns, nil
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
