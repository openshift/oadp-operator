<hr style="height:1px;border:none;color:#333;">
<h1 align="center">Pod Configuration (podConfig)</h1>
<hr style="height:1px;border:none;color:#333;">

The `podConfig` field is available under both `configuration.velero` and `configuration.nodeAgent` in the DataProtectionApplication (DPA) CR. It allows customizing the pod scheduling and runtime configuration for Velero Deployment pods and Node Agent DaemonSet pods respectively.

See also the [Red Hat PodConfig API reference](https://docs.redhat.com/en/documentation/openshift_container_platform/4.18/html/backup_and_restore/oadp-application-backup-and-restore#podconfig-type_oadp-api) for the official supported documentation.

All available `podConfig` fields can be discovered from your cluster using:

```
oc explain dataprotectionapplication.spec.configuration.velero.podConfig
oc explain dataprotectionapplication.spec.configuration.nodeAgent.podConfig
```

The full CRD schema can also be inspected with:

```
oc get crd dataprotectionapplications.oadp.openshift.io -o yaml
```

### Available Fields

| Field | Type | Description |
|-------|------|-------------|
| `tolerations` | `[]corev1.Toleration` | Tolerations to apply to the pod, allowing scheduling on tainted nodes |
| `nodeSelector` | `map[string]string` | Node labels required for pod scheduling |
| `resourceAllocations` | `corev1.ResourceRequirements` | CPU, memory, and ephemeral-storage resource requests and limits |
| `labels` | `map[string]string` | Additional labels to add to pods |
| `env` | `[]corev1.EnvVar` | Environment variables to add to the pod |
| `hostAliases` | `[]corev1.HostAlias` | Hostname to IP entries to add to the pod's `/etc/hosts` file |

### Tolerations

To schedule Velero or Node Agent pods on nodes with taints, configure tolerations under `podConfig`.

This is commonly needed when:
- Critical workloads run on tainted nodes and Node Agent must be present for PVC backup
- Infrastructure nodes have taints that prevent general workload scheduling

**Example: Node Agent on tainted nodes**

If your cluster has nodes with taint `critical=reserved:NoSchedule` and you need Node Agent pods to run there for PVC data backup:

```yaml
apiVersion: oadp.openshift.io/v1alpha1
kind: DataProtectionApplication
metadata:
  name: dpa-sample
  namespace: openshift-adp
spec:
  configuration:
    nodeAgent:
      enable: true
      uploaderType: kopia
      podConfig:
        tolerations:
          - key: "critical"
            operator: "Equal"
            value: "reserved"
            effect: "NoSchedule"
    velero:
      defaultPlugins:
        - openshift
        - csi
  backupLocations:
    - velero:
        provider: aws
        default: true
        objectStorage:
          bucket: my-bucket
          prefix: my-prefix
        config:
          region: us-east-1
        credential:
          name: cloud-credentials
          key: cloud
```

**Example: Velero on tainted nodes**

```yaml
  configuration:
    velero:
      podConfig:
        tolerations:
          - key: "node-role.kubernetes.io/infra"
            operator: "Exists"
            effect: "NoSchedule"
```

<b>Note:</b> Tolerations must be placed under `podConfig`, not directly under `nodeAgent` or `velero`. For example, `spec.configuration.nodeAgent.tolerations` is **not valid** and will be rejected by CRD validation. The correct path is `spec.configuration.nodeAgent.podConfig.tolerations`.

### Node Selector

To restrict Velero or Node Agent pods to specific nodes, use `nodeSelector` under `podConfig`.

```yaml
  configuration:
    velero:
      podConfig:
        nodeSelector:
          node-role.kubernetes.io/infra: ""
    nodeAgent:
      enable: true
      uploaderType: kopia
      podConfig:
        nodeSelector:
          node-role.kubernetes.io/infra: ""
```

<b>Note:</b> Like tolerations, `nodeSelector` must be placed under `podConfig`. The path `spec.configuration.nodeAgent.nodeSelector` is **not valid**.

### Resource Allocations

See [resource_req_limits.md](resource_req_limits.md) for detailed documentation on setting CPU, memory, and ephemeral-storage resource requests and limits.

### Labels

To add custom labels to Velero or Node Agent pods:

```yaml
  configuration:
    velero:
      podConfig:
        labels:
          app.kubernetes.io/part-of: "backup-system"
    nodeAgent:
      enable: true
      uploaderType: kopia
      podConfig:
        labels:
          app.kubernetes.io/part-of: "backup-system"
```

### Environment Variables

To set environment variables on Velero or Node Agent pods:

```yaml
  configuration:
    velero:
      podConfig:
        env:
          - name: HTTP_PROXY
            value: "http://proxy.example.com:8080"
          - name: HTTPS_PROXY
            value: "http://proxy.example.com:8080"
          - name: NO_PROXY
            value: ".cluster.local,.svc,10.0.0.0/8"
```

### Host Aliases

Use `hostAliases` when a hostname must resolve to a specific IP address that the cluster DNS doesn't resolve, or resolves differently. A common case is a backup storage location reached through a gateway: the TLS certificate is issued for a hostname, but the pods must connect to the gateway IP. With `hostAliases`, the hostname resolves to the gateway IP inside the pod and BSL TLS verification keeps working, without changing the cluster DNS or setting `insecureSkipTLSVerify`.

The entries are added to the `/etc/hosts` file of the pods. They are managed by the operator, so hostAliases patched directly on the Velero Deployment or the Node Agent DaemonSet are overwritten on the next reconcile. Set them in the DPA instead.

```yaml
  configuration:
    velero:
      podConfig:
        hostAliases:
          - ip: "10.0.0.10"
            hostnames:
              - "s3.tenant-gateway.example.com"
    nodeAgent:
      enable: true
      uploaderType: kopia
      podConfig:
        hostAliases:
          - ip: "10.0.0.10"
            hostnames:
              - "s3.tenant-gateway.example.com"
```

Which `podConfig` to set depends on which pods access the backup storage location:

| Pods | Where hostAliases come from |
|------|-----------------------------|
| Velero server (backup metadata, BSL validation, plugins) | `configuration.velero.podConfig.hostAliases` |
| Kopia repository maintenance jobs | Inherited from the Velero Deployment, so `configuration.velero.podConfig.hostAliases` <sup>*</sup> |
| Node Agent | `configuration.nodeAgent.podConfig.hostAliases` |
| Data mover pods (CSI snapshot data movement) and file system backup/restore pods | Inherited from the Node Agent DaemonSet, so `configuration.nodeAgent.podConfig.hostAliases` <sup>*</sup> |

<sup>*</sup> Requires a Velero version that propagates hostAliases to these pods.

If you use data mover or file system backup, set the same entries on both `velero` and `nodeAgent`. The settings aren't copied from one to the other.

<b>Note:</b> The operator validates each entry: `ip` must be a valid IPv4 or IPv6 address, and `hostnames` must contain at least one valid lowercase RFC 1123 hostname. If an entry is invalid, the DPA reports a reconcile error and the Velero Deployment and Node Agent DaemonSet are not updated.
