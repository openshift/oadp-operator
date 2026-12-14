package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	snapshotv1api "github.com/kubernetes-csi/external-snapshotter/client/v6/apis/volumesnapshot/v1"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
)

const (
	scopeOperatorNamespace = "openshift-adp"
	scopeTenantNamespace   = "tenant-a"
	scopeVictimNamespace   = "victim"
)

func TestIsOperatorNamespace(t *testing.T) {
	tests := []struct {
		name              string
		namespace         string
		operatorNamespace string
		want              bool
	}{
		{"operator namespace", scopeOperatorNamespace, scopeOperatorNamespace, true},
		{"tenant namespace", scopeTenantNamespace, scopeOperatorNamespace, false},
		{"empty namespace", "", scopeOperatorNamespace, false},
		{"operator namespace not configured", scopeOperatorNamespace, "", false},
		{"both empty", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, isOperatorNamespace(tt.namespace, tt.operatorNamespace))
		})
	}
}

func TestSnapshotTestNamespaceAllowed(t *testing.T) {
	tests := []struct {
		name         string
		dptNamespace string
		pvcNamespace string
		want         bool
	}{
		{"DPT in operator namespace, PVC in app namespace", scopeOperatorNamespace, "mysql-persistent", true},
		{"DPT in operator namespace, PVC in operator namespace", scopeOperatorNamespace, scopeOperatorNamespace, true},
		{"DPT in tenant namespace, PVC in same namespace", scopeTenantNamespace, scopeTenantNamespace, true},
		{"DPT in tenant namespace, PVC in another namespace", scopeTenantNamespace, scopeVictimNamespace, false},
		{"DPT in tenant namespace, PVC in operator namespace", scopeTenantNamespace, scopeOperatorNamespace, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, snapshotTestNamespaceAllowed(tt.dptNamespace, tt.pvcNamespace, scopeOperatorNamespace))
		})
	}
}

// failOnAPICalls fails the test if the reconciler touches the API server at
// all. An ignored object must not cause any reads or writes.
func failOnAPICalls(t *testing.T) interceptor.Funcs {
	t.Helper()
	return interceptor.Funcs{
		Get: func(_ context.Context, _ client.WithWatch, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
			t.Errorf("unexpected Get of %T %s", obj, key)
			return nil
		},
		List: func(_ context.Context, _ client.WithWatch, list client.ObjectList, _ ...client.ListOption) error {
			t.Errorf("unexpected List of %T", list)
			return nil
		},
		Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
			t.Errorf("unexpected Create of %T %s/%s", obj, obj.GetNamespace(), obj.GetName())
			return nil
		},
		Update: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.UpdateOption) error {
			t.Errorf("unexpected Update of %T %s/%s", obj, obj.GetNamespace(), obj.GetName())
			return nil
		},
		Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			t.Errorf("unexpected Patch of %T %s/%s", obj, obj.GetNamespace(), obj.GetName())
			return nil
		},
		SubResourceUpdate: func(_ context.Context, _ client.Client, _ string, obj client.Object, _ ...client.SubResourceUpdateOption) error {
			t.Errorf("unexpected status Update of %T %s/%s", obj, obj.GetNamespace(), obj.GetName())
			return nil
		},
		SubResourcePatch: func(_ context.Context, _ client.Client, _ string, obj client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
			t.Errorf("unexpected status Patch of %T %s/%s", obj, obj.GetNamespace(), obj.GetName())
			return nil
		},
	}
}

func scopeScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, oadpv1alpha1.AddToScheme(scheme))
	require.NoError(t, snapshotv1api.AddToScheme(scheme))
	return scheme
}

// Reconcilers must ignore objects outside the operator namespace, and must
// ignore everything when the operator namespace is not configured.
func TestReconcilers_IgnoreObjectsOutsideOperatorNamespace(t *testing.T) {
	cases := []struct {
		name              string
		namespace         string
		operatorNamespace string
	}{
		{"tenant namespace", scopeTenantNamespace, scopeOperatorNamespace},
		{"operator namespace not configured", scopeOperatorNamespace, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "obj", Namespace: tc.namespace}}
			objMeta := metav1.ObjectMeta{Name: "obj", Namespace: tc.namespace}

			t.Run("DataProtectionApplication", func(t *testing.T) {
				c := fake.NewClientBuilder().WithScheme(scopeScheme(t)).
					WithObjects(&oadpv1alpha1.DataProtectionApplication{ObjectMeta: objMeta}).
					WithInterceptorFuncs(failOnAPICalls(t)).Build()
				r := &DataProtectionApplicationReconciler{
					Client:            c,
					Scheme:            c.Scheme(),
					EventRecorder:     record.NewFakeRecorder(10),
					OperatorNamespace: tc.operatorNamespace,
				}
				result, err := r.Reconcile(context.Background(), req)
				require.NoError(t, err)
				require.Zero(t, result.RequeueAfter)
			})

			t.Run("CloudStorage", func(t *testing.T) {
				c := fake.NewClientBuilder().WithScheme(scopeScheme(t)).
					WithObjects(&oadpv1alpha1.CloudStorage{ObjectMeta: objMeta}).
					WithInterceptorFuncs(failOnAPICalls(t)).Build()
				r := &CloudStorageReconciler{
					Client:            c,
					Scheme:            c.Scheme(),
					Log:               logr.Discard(),
					EventRecorder:     record.NewFakeRecorder(10),
					OperatorNamespace: tc.operatorNamespace,
				}
				result, err := r.Reconcile(context.Background(), req)
				require.NoError(t, err)
				require.Zero(t, result.RequeueAfter)
			})

			t.Run("DataProtectionTest", func(t *testing.T) {
				c := fake.NewClientBuilder().WithScheme(scopeScheme(t)).
					WithObjects(&oadpv1alpha1.DataProtectionTest{ObjectMeta: objMeta}).
					WithInterceptorFuncs(failOnAPICalls(t)).Build()
				r := &DataProtectionTestReconciler{
					Client:            c,
					Scheme:            c.Scheme(),
					Log:               logr.Discard(),
					OperatorNamespace: tc.operatorNamespace,
				}
				result, err := r.Reconcile(context.Background(), req)
				require.NoError(t, err)
				require.Zero(t, result.RequeueAfter)
			})
		})
	}
}

// A DataProtectionTest outside the operator namespace must not create a
// VolumeSnapshot for a PVC in another namespace.
func TestRunSnapshotTests_RefusesPVCInOtherNamespaceForNonOperatorDPT(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(scopeScheme(t)).Build()
	r := &DataProtectionTestReconciler{
		Client:            c,
		ClusterWideClient: c,
		Log:               logr.Discard(),
		OperatorNamespace: scopeOperatorNamespace,
	}
	dpt := &oadpv1alpha1.DataProtectionTest{
		ObjectMeta: metav1.ObjectMeta{Name: "dpt", Namespace: scopeTenantNamespace},
		Spec: oadpv1alpha1.DataProtectionTestSpec{
			CSIVolumeSnapshotTestConfigs: []oadpv1alpha1.CSIVolumeSnapshotTestConfig{{
				SnapshotClassName: "csi-snapclass",
				VolumeSnapshotSource: oadpv1alpha1.VolumeSnapshotSource{
					PersistentVolumeClaimName:      "victim-pvc",
					PersistentVolumeClaimNamespace: scopeVictimNamespace,
				},
				Timeout: metav1.Duration{Duration: time.Second},
			}},
		},
	}

	err := r.runSnapshotTests(context.Background(), dpt)
	require.Error(t, err)

	require.Len(t, dpt.Status.SnapshotTests, 1)
	require.Equal(t, "Failed", dpt.Status.SnapshotTests[0].Status)
	require.True(t, strings.Contains(dpt.Status.SnapshotTests[0].ErrorMessage, "can only test PVCs in its own namespace"),
		"unexpected error message: %s", dpt.Status.SnapshotTests[0].ErrorMessage)
	require.Equal(t, "0/1 passed", dpt.Status.SnapshotSummary)

	snapshots := &snapshotv1api.VolumeSnapshotList{}
	require.NoError(t, c.List(context.Background(), snapshots))
	require.Empty(t, snapshots.Items, "no VolumeSnapshot should be created")
}
