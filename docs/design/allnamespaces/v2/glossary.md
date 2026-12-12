# Glossary

## OLM and installation

| Term | Meaning |
|---|---|
| **OLM** | Operator Lifecycle Manager. In this directory, OLMv0 unless OLMv1 is named. |
| **OLMv0** | Classic OLM: `CatalogSource`, `OperatorGroup`, `Subscription`, `InstallPlan`, `ClusterServiceVersion` (CSV). |
| **OLMv1** | Cluster-scoped OLM using `ClusterCatalog` and `ClusterExtension`. No user-selectable install mode, but it still validates CSV `installModes` and renders CSV RBAC. |
| **Operator** | The OADP controller manager. One per install, runs in the install namespace, not an operand, not FCFS. |
| **OperatorGroup** | OLMv0 object selecting the install mode by choosing target namespaces. |
| **Subscription** | OLMv0 install request selecting package, channel, starting CSV. |
| **InstallPlan** | OLM's execution plan for a Subscription/CSV. |
| **CSV** | `ClusterServiceVersion`. Declares install modes, ServiceAccounts, RBAC, and the operator Deployment. |
| **Source CSV** | The CSV in the install namespace — the source of truth. |
| **Copied CSV** | OLM-created copy of the source CSV in another namespace (AllNamespaces). Not a source of truth. |
| **Install mode** | `OwnNamespace` or `AllNamespaces`, selected by the OperatorGroup. |
| **WATCH_NAMESPACE** | OLM-set env var from `olm.targetNamespaces`; install-mode signal only (`""` ⇒ AllNamespaces). Never used for resource lookups. |
| **OPERATOR_NAMESPACE** | Pod namespace via fieldRef; always the install namespace; never empty. |

## Namespaces and tenancy

| Term | Meaning |
|---|---|
| **Install namespace** | Where OLM installs the operator (in OADP, `openshift-adp`). |
| **Operator namespace** | Same as install namespace when talking about where the operator lives. |
| **Tenant namespace** | An allowlisted namespace other than the install namespace, where tenant CRs and their workloads run. |
| **Tenant** | A namespace-scoped administrative boundary. The allowlist decides whether OADP reconciles tenant CRs there. |
| **Tenant admin** | Administrator of a tenant namespace. The allowlist is the cluster-admin's decision to trust that admin with OADP CR creation. |
| **Cluster-admin** | The cluster-scoped administrator who manages the tenant allowlist. |
| **OwnNamespace** | OLMv0 install mode where the operator watches only its namespace. |
| **AllNamespaces** | OLMv0 install mode where the operator is installed with a global OperatorGroup. |
| **Allowlist** | `oadp-tenant-namespace-allowlist`. The cluster-admin-controlled list; the operator namespace is implicit. |
| **Allowlist revocation** | Removing a namespace from the allowlist revokes the tenant's workload ClusterRoleBindings; workloads and SAs remain; reconciles stop. |

## OADP objects and workloads

| Term | Meaning |
|---|---|
| **DPA** | `DataProtectionApplication`. Requests Velero and related workloads in a namespace. |
| **DPT** | `DataProtectionTest`. One-shot diagnostic CR (upload speed, bucket metadata, snapshot behavior). |
| **CloudStorage** | Requests a bucket (S3/GCS/Azure) be provisioned for object storage. |
| **Workload** | A runtime component created for a DPA: Velero, NodeAgent, NAC, VMFR, kubevirt-datamover. |
| **Operand** | An optional workload enabled by a DPA: NAC, VMFR, kubevirt-datamover. Velero and NodeAgent are core workloads. |
| **Singleton operand** | An operand with at most one instance across the cluster: kubevirt-datamover. NAC and VMFR are operator-namespace-only and outside the singleton model. |
| **FCFS** | First-come-first-served. The first allowlisted DPA to create the kubevirt-datamover Deployment owns it; the loser's operand is rejected with `SingletonAlreadyOwned`. |
| **OperandNotAllowed** | DPA condition reason when an operand is refused (operator-namespace-only, or namespace not allowed). The DPA reconciles the rest normally. |
| **SingletonAlreadyOwned** | DPA condition reason when the kubevirt-datamover operand is already owned by another namespace; DPA reconciles normally. |
| **UnsupportedOverridesIgnored** | DPA condition reason when `spec.unsupportedOverrides` are ignored outside the operator namespace. |
| **BucketNotOwned** | CloudStorage condition reason when a pre-existing bucket lacks the `oadp_owned` tag; the operator never adopts it. |

## RBAC

| Term | Meaning |
|---|---|
| **ServiceAccount (SA)** | Kubernetes identity for a pod. |
| **Role / RoleBinding** | Namespace-scoped permission set and its binding. |
| **ClusterRole / ClusterRoleBinding (CRB)** | Cluster-scoped permission set and its binding. |
| **Stable ClusterRole** | An operator-managed shared ClusterRole such as `oadp-velero`; owned by no DPA. |
| **`permissions`** | CSV field for namespaced RBAC; OLM creates Roles/RoleBindings in the install namespace. |
| **`clusterPermissions`** | CSV field for cluster RBAC; OLM creates ClusterRoles/CRBs. |
| **Lifted RBAC** | OLM's AllNamespaces behavior of creating ClusterRoles/CRBs from `permissions` in addition to the namespaced originals. |
| **OLM-owned** | Created/managed by OLM from the CSV; the operator does not owner-ref or delete it. |
| **Operator-owned** | Created/managed by OADP; tenant SAs are owner-ref'd to the DPA. |
| **`oadp_owned`** | Tag/label/metadata key written at bucket creation marking the bucket as operator-created. |
