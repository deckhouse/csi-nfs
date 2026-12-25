---
title: "Module csi-nfs"
description: "The csi-nfs module: General Concepts and Principles."
---

The `csi-nfs` module provides a CSI driver for managing NFS volumes in Kubernetes.
Use it to provision PersistentVolumes on an NFS server through the [NFSStorageClass](./cr.html#nfsstorageclass) custom resources.

## Main features

The `csi-nfs` module provides the following capabilities:

- Provision NFS-backed PersistentVolumes through the NFSStorageClass custom resource.
- Support RWO and RWX access modes, including RWX in Deckhouse Virtualization Platform.
- Restrict volume mounting to selected cluster nodes with the [`workloadNodes`](./cr.html#nfsstorageclass-v1alpha1-spec-workloadnodes) parameter.
- Support RPC-with-TLS mode (`tls` / `mtls`) for connections to an NFS server (in commercial editions of DKP).
- Clean volume data before PV deletion with the [`volumeCleanup`](./cr.html#nfsstorageclass-v1alpha1-spec-volumecleanup) parameter (in commercial editions of DKP).

{{< alert level="info" >}}
StorageClasses for the CSI driver `nfs.csi.k8s.io` are created only through the [NFSStorageClass](./cr.html#nfsstorageclass) resource. Creating regular StorageClass resources for this CSI driver is prohibited.
{{< /alert >}}

## Configuration validation

The module requires Kubernetes 1.30 or newer. ValidatingAdmissionPolicies protect StorageClasses and check NFSStorageClass settings against the csi-nfs ModuleConfig (Module in Module v2). Admission denials return HTTP 403 with `ValidatingAdmissionPolicy '<name>' with binding '<name>' denied request: <message>`. Changes to class metadata and status remain possible when its configuration is invalid.

For a class with TLS or mTLS enabled, the controller parses the certificates in `spec.tlsParameters.ca`. A value that passes the format check of the resource but does not decode to valid PEM certificates is accepted by the API; the controller then sets `status.phase: Failed` and the `Ready=False` condition with reason `InvalidConfiguration` and the error in its message, and does not create or update the StorageClass.

## System requirements and recommendations

### Requirements

Before using the module, make sure the following requirements are met:

- Use stock kernels provided with [supported distributions](/products/kubernetes-platform/documentation/v1/supported_versions.html#linux);
- Ensure that the NFS server is correctly configured and running:
  - For DKP modules where StorageClass is used, it may be necessary to allow access to clients with root privileges. In Linux, this is implemented via the `no_root_squash` option. On other operating systems and storage systems, a similar setting may have a different name;
  - For virtual disk storage in the [Deckhouse Virtualization Platform](/products/virtualization-platform/documentation/), the `no_root_squash` option is mandatory.
- To support RPC-with-TLS, the Linux kernel of the nodes must be built with the `CONFIG_TLS` and `CONFIG_NET_HANDSHAKE` options. `CONFIG_NET_HANDSHAKE` is usually present in kernels 6.5 and later. The operating systems and kernels checked so far are listed in the [FAQ](./faq.html#which-operating-systems-and-kernels-support-rpc-with-tls).
- Volume snapshots require the [storage-foundation](/modules/storage-foundation/) module. Without it, the rest of the module keeps working and no VolumeSnapshotClass is created.

### Recommendations

For module pods to restart when the [`tlsParameters`](./configuration.html#parameters-tlsparameters) parameter is changed, make sure the [`pod-reloader`](/modules/pod-reloader/) module is enabled (enabled by default).

## Limitations

### Inline volumes

An inline CSI volume of `nfs.csi.k8s.io` (a `csi` volume in the pod spec) cannot mount an NFS server inside the cluster: when the server resolves to an address in the pod or service network of the cluster, the pod fails to start with `PermissionDenied`. The node plugin mounts from the node, and a server in the cluster that admits the nodes would otherwise give any pod that knows its address everything it exports. Mount such a server through a PersistentVolume of an `NFSStorageClass`. Inline volumes of servers outside the cluster work as before.

### Creating volume snapshots

When creating snapshots of NFS volumes, it is important to understand their creation scheme and associated limitations. Avoid using snapshots in `csi-nfs` when possible:

1. The CSI driver creates a snapshot at the NFS server level.
1. For this, tar is used, which packages the volume contents, with all the limitations that may arise from this.
1. **Before creating a snapshot, be sure to stop the workload** (pods) using the NFS volume.
1. NFS does not ensure atomicity of operations at the file system level when creating a snapshot.

### RPC-with-TLS mode limitations

The following limitations apply to RPC-with-TLS mode:

- For the `mtls` security policy, a node presents one client certificate on all its mounts: the one the module issues, or the one of `tlsParameters.mtls`.
- A single NFS server cannot simultaneously operate in different security modes: `tls`, `mtls`, and standard (non-TLS) mode.
- RPC-with-TLS uses the node-wide `tlshd` service provided by the `storage-foundation` module. Its host service masking and readiness are managed by `storage-foundation`; do not start another `tlshd` on the nodes.

## Quickstart

Run all commands on a machine that has administrator access to the Kubernetes API.

### Enabling the module

Perform the following steps:

1. [Enable the `csi-nfs` module](/modules/csi-nfs/configuration.html#enable). This will result in the following actions across all cluster nodes:
   - registration of the CSI driver;
   - launch of service pods for the `csi-nfs` components.

1. Wait for the module to become `Ready`:

   ```shell
   d8 k get module csi-nfs -w
   ```

### Creating a StorageClass

To create a StorageClass, use the [NFSStorageClass](./cr.html#nfsstorageclass) resource. Example:

```shell
d8 k apply -f - <<EOF
apiVersion: storage.deckhouse.io/v1alpha1
kind: NFSStorageClass
metadata:
  name: nfs-storage-class
spec:
  connection:
    host: 10.223.187.3
    share: /
    nfsVersion: "4.1"
  reclaimPolicy: Delete
  volumeBindingMode: WaitForFirstConsumer
  workloadNodes:
    nodeSelector:
      matchLabels:
        storage: "true"
EOF
```

CSI driver control pods are placed on cluster nodes according to the summarization of the [`workloadNodes`](./cr.html#nfsstorageclass-v1alpha1-spec-workloadnodes) parameters from all NFSStorageClass resources. If the `workloadNodes` parameter is missing in an NFSStorageClass, the workload will be placed on all nodes. For a class with TLS, the [nodes without RPC-with-TLS support](./faq.html#which-operating-systems-and-kernels-support-rpc-with-tls) are always excluded.

A directory `<directory from share>/<PV name>` will be created for each PV. To name the directories after the PVCs, use the `spec.connection.subDir` parameter, see [the FAQ](./faq.html#how-to-set-the-name-of-the-volume-directory-on-the-nfs-server).
