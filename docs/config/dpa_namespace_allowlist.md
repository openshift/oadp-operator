# Restrict DPA Reconciliation to Specific Namespaces

When the OADP Operator is installed in `AllNamespaces` mode, one operator
instance can reconcile a `DataProtectionApplication` (DPA) in any namespace.
The namespace allowlist ConfigMap lets a cluster administrator control which
namespaces are actually allowed to reconcile a DPA.

This setting only applies to `AllNamespaces` install mode. In `OwnNamespace`
mode the operator ignores the ConfigMap and only reconciles the namespace it is
installed in.

## Default behavior

- **ConfigMap does not exist:** only the operator's own namespace (usually
  `openshift-adp`) may reconcile a DPA. DPAs in other namespaces are denied.
- **ConfigMap exists:** the ConfigMap is authoritative. Only namespaces listed
  under the `namespaces` key may reconcile a DPA. The operator namespace is not
  implicit; include it explicitly if its DPA should continue to reconcile.
- **ConfigMap exists but `namespaces` is missing or empty:** no namespaces are
  allowed.

The operator does not create or modify this ConfigMap. It must be created and
managed by a cluster administrator in the operator's own namespace.

## ConfigMap format

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: oadp-dpa-namespace-allowlist
  namespace: openshift-adp
data:
  namespaces: |
    openshift-adp
    tenant-a
    tenant-b
```

Namespace names can be separated by commas, newlines, or whitespace:

```yaml
data:
  namespaces: "openshift-adp,tenant-a,tenant-b"
```

Only exact namespace names are supported. Wildcards and regular expressions
are not.

## Applying the allowlist

Replace `openshift-adp` with the namespace where the operator is installed and
list every namespace that should be allowed to reconcile a DPA:

```sh
oc apply -f - <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: oadp-dpa-namespace-allowlist
  namespace: openshift-adp
data:
  namespaces: |
    openshift-adp
    tenant-a
EOF
```

Changes are picked up without restarting the operator. Creating, updating, or
deleting the ConfigMap causes the controller to re-evaluate all DPAs.

To allow another namespace, add it to the list. To stop reconciling a
namespace, remove it from the list or delete the ConfigMap:

```sh
oc delete configmap oadp-dpa-namespace-allowlist -n openshift-adp
```

Deleting the ConfigMap reverts to the default: only the operator namespace may
reconcile a DPA.

## Denied DPAs

When a DPA is in a namespace that is not allowed, the operator does not
reconcile it and does not create or update any of its resources. This includes
the `velero` ServiceAccount, the per-namespace `oadp-velero-<namespace>`
ClusterRoleBinding, the Velero deployment, and the node-agent DaemonSet.

The DPA reports the denial in its status:

```yaml
status:
  conditions:
    - type: Reconciled
      status: "False"
      reason: NamespaceNotAllowed
      message: 'namespace "tenant-a" is not allowed to reconcile DataProtectionApplication: not listed in ConfigMap "openshift-adp/oadp-dpa-namespace-allowlist" key "namespaces"'
```

Check DPAs across all namespaces with:

```sh
oc get dpa -A
```

Removing a namespace from the allowlist is non-destructive. Existing Velero and
node-agent workloads in that namespace keep running, but the operator stops
reconciling them and marks the DPA `Reconciled=False`. To decommission the
workloads, delete the DPA.
