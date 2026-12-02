package controller

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	oadpv1alpha1 "github.com/openshift/oadp-operator/api/v1alpha1"
	"github.com/openshift/oadp-operator/pkg/common"
)

const (
	allowlistOperatorNamespace = "openshift-adp"
	allowlistTenantNamespace   = "tenant-a"
	allowlistOtherNamespace    = "tenant-b"
)

func newNamespaceAllowlistTestClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatalf("unable to add Kubernetes scheme: %v", err)
	}
	if err := oadpv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("unable to add OADP scheme: %v", err)
	}
	return fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&oadpv1alpha1.DataProtectionApplication{}).
		WithObjects(objs...).
		Build()
}

func namespaceAllowlistConfigMap(namespace, name string, data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Data: data,
	}
}

func TestParseNamespaceAllowlist(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want map[string]struct{}
	}{
		{
			name: "empty",
			raw:  "",
			want: map[string]struct{}{},
		},
		{
			name: "comma separated",
			raw:  "openshift-adp,tenant-a,tenant-b",
			want: map[string]struct{}{"openshift-adp": {}, "tenant-a": {}, "tenant-b": {}},
		},
		{
			name: "newline separated",
			raw:  "openshift-adp\ntenant-a\n",
			want: map[string]struct{}{"openshift-adp": {}, "tenant-a": {}},
		},
		{
			name: "mixed separators and whitespace",
			raw:  "  openshift-adp,\n\ttenant-a  tenant-b ",
			want: map[string]struct{}{"openshift-adp": {}, "tenant-a": {}, "tenant-b": {}},
		},
		{
			name: "duplicates ignored",
			raw:  "tenant-a,tenant-a",
			want: map[string]struct{}{"tenant-a": {}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseNamespaceAllowlist(tt.raw)
			if len(got) != len(tt.want) {
				t.Fatalf("parseNamespaceAllowlist() = %v, want %v", got, tt.want)
			}
			for namespace := range tt.want {
				if _, ok := got[namespace]; !ok {
					t.Errorf("parseNamespaceAllowlist() missing %q", namespace)
				}
			}
		})
	}
}

func TestIsDPANamespaceAllowed(t *testing.T) {
	tests := []struct {
		name                string
		operatorNamespace   string
		allNamespaces       bool
		namespace           string
		objects             []client.Object
		wantAllowed         bool
		wantMessageContains string
	}{
		{
			name:              "unconfigured reconciler skips the gate",
			operatorNamespace: "",
			allNamespaces:     true,
			namespace:         allowlistTenantNamespace,
			wantAllowed:       true,
		},
		{
			name:              "OwnNamespace allows the operator namespace",
			operatorNamespace: allowlistOperatorNamespace,
			allNamespaces:     false,
			namespace:         allowlistOperatorNamespace,
			wantAllowed:       true,
		},
		{
			name:                "OwnNamespace denies another namespace",
			operatorNamespace:   allowlistOperatorNamespace,
			allNamespaces:       false,
			namespace:           allowlistTenantNamespace,
			wantAllowed:         false,
			wantMessageContains: "OwnNamespace",
		},
		{
			name:              "AllNamespaces without ConfigMap allows the operator namespace",
			operatorNamespace: allowlistOperatorNamespace,
			allNamespaces:     true,
			namespace:         allowlistOperatorNamespace,
			wantAllowed:       true,
		},
		{
			name:                "AllNamespaces without ConfigMap denies another namespace",
			operatorNamespace:   allowlistOperatorNamespace,
			allNamespaces:       true,
			namespace:           allowlistTenantNamespace,
			wantAllowed:         false,
			wantMessageContains: "does not exist",
		},
		{
			name:              "AllNamespaces with ConfigMap allows a listed namespace",
			operatorNamespace: allowlistOperatorNamespace,
			allNamespaces:     true,
			namespace:         allowlistTenantNamespace,
			objects: []client.Object{namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName,
				map[string]string{common.DPANamespaceAllowlistConfigMapKey: "openshift-adp,tenant-a"})},
			wantAllowed: true,
		},
		{
			name:                "AllNamespaces with ConfigMap denies an unlisted namespace",
			operatorNamespace:   allowlistOperatorNamespace,
			allNamespaces:       true,
			namespace:           allowlistTenantNamespace,
			objects:             []client.Object{namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName, map[string]string{common.DPANamespaceAllowlistConfigMapKey: "openshift-adp"})},
			wantAllowed:         false,
			wantMessageContains: "not listed",
		},
		{
			name:                "AllNamespaces ConfigMap is authoritative for the operator namespace",
			operatorNamespace:   allowlistOperatorNamespace,
			allNamespaces:       true,
			namespace:           allowlistOperatorNamespace,
			objects:             []client.Object{namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName, map[string]string{common.DPANamespaceAllowlistConfigMapKey: "tenant-a"})},
			wantAllowed:         false,
			wantMessageContains: "not listed",
		},
		{
			name:                "AllNamespaces empty ConfigMap denies everything",
			operatorNamespace:   allowlistOperatorNamespace,
			allNamespaces:       true,
			namespace:           allowlistOperatorNamespace,
			objects:             []client.Object{namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName, map[string]string{})},
			wantAllowed:         false,
			wantMessageContains: "does not contain key",
		},
		{
			name:                "ConfigMap in another namespace is ignored",
			operatorNamespace:   allowlistOperatorNamespace,
			allNamespaces:       true,
			namespace:           allowlistTenantNamespace,
			objects:             []client.Object{namespaceAllowlistConfigMap(allowlistTenantNamespace, common.DPANamespaceAllowlistConfigMapName, map[string]string{common.DPANamespaceAllowlistConfigMapKey: "tenant-a"})},
			wantAllowed:         false,
			wantMessageContains: "does not exist",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &DataProtectionApplicationReconciler{
				Client:            newNamespaceAllowlistTestClient(t, tt.objects...),
				OperatorNamespace: tt.operatorNamespace,
				AllNamespaces:     tt.allNamespaces,
			}
			allowed, message, err := r.isDPANamespaceAllowed(context.Background(), tt.namespace)
			if err != nil {
				t.Fatalf("isDPANamespaceAllowed() unexpected error: %v", err)
			}
			if allowed != tt.wantAllowed {
				t.Fatalf("isDPANamespaceAllowed() allowed = %v, want %v (message: %s)", allowed, tt.wantAllowed, message)
			}
			if tt.wantMessageContains != "" && !strings.Contains(message, tt.wantMessageContains) {
				t.Errorf("isDPANamespaceAllowed() message = %q, want substring %q", message, tt.wantMessageContains)
			}
		})
	}
}

func TestDPANamespaceAllowlistConfigMapPredicate(t *testing.T) {
	predicate := dpaNamespaceAllowlistConfigMapPredicate(allowlistOperatorNamespace)
	matchingConfigMap := namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName,
		map[string]string{common.DPANamespaceAllowlistConfigMapKey: "tenant-a"})

	tests := []struct {
		name  string
		match func() bool
		want  bool
	}{
		{
			name: "create matching ConfigMap",
			match: func() bool {
				return predicate.Create(event.CreateEvent{Object: matchingConfigMap})
			},
			want: true,
		},
		{
			name: "create wrong name",
			match: func() bool {
				return predicate.Create(event.CreateEvent{Object: namespaceAllowlistConfigMap(allowlistOperatorNamespace, "other", nil)})
			},
			want: false,
		},
		{
			name: "create wrong namespace",
			match: func() bool {
				return predicate.Create(event.CreateEvent{Object: namespaceAllowlistConfigMap(allowlistTenantNamespace, common.DPANamespaceAllowlistConfigMapName, nil)})
			},
			want: false,
		},
		{
			name: "update namespace list changed",
			match: func() bool {
				return predicate.Update(event.UpdateEvent{
					ObjectOld: namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName,
						map[string]string{common.DPANamespaceAllowlistConfigMapKey: "tenant-b"}),
					ObjectNew: matchingConfigMap,
				})
			},
			want: true,
		},
		{
			name: "update namespace list unchanged",
			match: func() bool {
				return predicate.Update(event.UpdateEvent{
					ObjectOld: namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName,
						map[string]string{common.DPANamespaceAllowlistConfigMapKey: "tenant-a"}),
					ObjectNew: namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName,
						map[string]string{common.DPANamespaceAllowlistConfigMapKey: "tenant-a", "unrelated": "value"}),
				})
			},
			want: false,
		},
		{
			name: "delete matching ConfigMap",
			match: func() bool {
				return predicate.Delete(event.DeleteEvent{Object: matchingConfigMap})
			},
			want: true,
		},
		{
			name: "delete wrong ConfigMap",
			match: func() bool {
				return predicate.Delete(event.DeleteEvent{Object: namespaceAllowlistConfigMap(allowlistOperatorNamespace, "other", nil)})
			},
			want: false,
		},
		{
			name: "generic matching ConfigMap",
			match: func() bool {
				return predicate.Generic(event.GenericEvent{Object: matchingConfigMap})
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.match(); got != tt.want {
				t.Errorf("predicate match = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMapDPANamespaceAllowlistConfigMap(t *testing.T) {
	dpaOne := &oadpv1alpha1.DataProtectionApplication{
		ObjectMeta: metav1.ObjectMeta{Name: "dpa-one", Namespace: allowlistOperatorNamespace},
	}
	dpaTwo := &oadpv1alpha1.DataProtectionApplication{
		ObjectMeta: metav1.ObjectMeta{Name: "dpa-two", Namespace: allowlistTenantNamespace},
	}
	matchingConfigMap := namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName, nil)

	t.Run("enqueues all DPAs", func(t *testing.T) {
		r := &DataProtectionApplicationReconciler{
			Client:            newNamespaceAllowlistTestClient(t, dpaOne, dpaTwo),
			OperatorNamespace: allowlistOperatorNamespace,
			AllNamespaces:     true,
		}
		requests := r.mapDPANamespaceAllowlistConfigMap(context.Background(), matchingConfigMap)
		if len(requests) != 2 {
			t.Fatalf("mapDPANamespaceAllowlistConfigMap() returned %d requests, want 2", len(requests))
		}
		got := map[string]struct{}{}
		for _, request := range requests {
			got[request.NamespacedName.String()] = struct{}{}
		}
		for _, want := range []reconcile.Request{
			{NamespacedName: types.NamespacedName{Name: dpaOne.Name, Namespace: dpaOne.Namespace}},
			{NamespacedName: types.NamespacedName{Name: dpaTwo.Name, Namespace: dpaTwo.Namespace}},
		} {
			if _, ok := got[want.NamespacedName.String()]; !ok {
				t.Errorf("mapDPANamespaceAllowlistConfigMap() missing request for %s", want.NamespacedName)
			}
		}
	})

	t.Run("ignores non-matching ConfigMap", func(t *testing.T) {
		r := &DataProtectionApplicationReconciler{
			Client:            newNamespaceAllowlistTestClient(t, dpaOne),
			OperatorNamespace: allowlistOperatorNamespace,
			AllNamespaces:     true,
		}
		if got := r.mapDPANamespaceAllowlistConfigMap(context.Background(), namespaceAllowlistConfigMap(allowlistOperatorNamespace, "other", nil)); got != nil {
			t.Errorf("mapDPANamespaceAllowlistConfigMap() = %v, want nil", got)
		}
	})

	t.Run("ignores ConfigMap when not in AllNamespaces mode", func(t *testing.T) {
		r := &DataProtectionApplicationReconciler{
			Client:            newNamespaceAllowlistTestClient(t, dpaOne),
			OperatorNamespace: allowlistOperatorNamespace,
			AllNamespaces:     false,
		}
		if got := r.mapDPANamespaceAllowlistConfigMap(context.Background(), matchingConfigMap); got != nil {
			t.Errorf("mapDPANamespaceAllowlistConfigMap() = %v, want nil", got)
		}
	})
}

func TestReconcileNamespaceNotAllowed(t *testing.T) {
	dpa := &oadpv1alpha1.DataProtectionApplication{
		ObjectMeta: metav1.ObjectMeta{Name: "dpa", Namespace: allowlistTenantNamespace},
	}
	configMap := namespaceAllowlistConfigMap(allowlistOperatorNamespace, common.DPANamespaceAllowlistConfigMapName,
		map[string]string{common.DPANamespaceAllowlistConfigMapKey: allowlistOperatorNamespace})
	fakeClient := newNamespaceAllowlistTestClient(t, dpa, configMap)
	recorder := record.NewFakeRecorder(10)
	r := &DataProtectionApplicationReconciler{
		Client:            fakeClient,
		EventRecorder:     recorder,
		OperatorNamespace: allowlistOperatorNamespace,
		AllNamespaces:     true,
	}

	_, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: dpa.Name, Namespace: dpa.Namespace},
	})
	if err != nil {
		t.Fatalf("Reconcile() unexpected error: %v", err)
	}

	updated := &oadpv1alpha1.DataProtectionApplication{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: dpa.Name, Namespace: dpa.Namespace}, updated); err != nil {
		t.Fatalf("unable to get DPA: %v", err)
	}
	condition := apimeta.FindStatusCondition(updated.Status.Conditions, oadpv1alpha1.ConditionReconciled)
	if condition == nil {
		t.Fatal("expected Reconciled condition")
	}
	if condition.Status != metav1.ConditionFalse {
		t.Errorf("Reconciled condition status = %v, want %v", condition.Status, metav1.ConditionFalse)
	}
	if condition.Reason != oadpv1alpha1.ReconciledReasonNamespaceNotAllowed {
		t.Errorf("Reconciled condition reason = %q, want %q", condition.Reason, oadpv1alpha1.ReconciledReasonNamespaceNotAllowed)
	}
	if !strings.Contains(condition.Message, "not listed") {
		t.Errorf("Reconciled condition message = %q, want substring %q", condition.Message, "not listed")
	}

	deployments := &appsv1.DeploymentList{}
	if err := fakeClient.List(context.Background(), deployments, client.InNamespace(dpa.Namespace)); err != nil {
		t.Fatalf("unable to list deployments: %v", err)
	}
	if len(deployments.Items) != 0 {
		t.Errorf("expected no deployments in denied namespace, got %d", len(deployments.Items))
	}

	select {
	case recordedEvent := <-recorder.Events:
		if !strings.Contains(recordedEvent, oadpv1alpha1.ReconciledReasonNamespaceNotAllowed) {
			t.Errorf("recorded event = %q, want reason %q", recordedEvent, oadpv1alpha1.ReconciledReasonNamespaceNotAllowed)
		}
	default:
		t.Fatal("expected a NamespaceNotAllowed warning event")
	}
}
