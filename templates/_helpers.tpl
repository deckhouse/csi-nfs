{{- define "module_klog_verbosity" }}
  {{- $logLevel := .Values.csiNfs.logLevel | default "INFO" }}
  {{- if eq $logLevel "ERROR" -}}
0
  {{- else if eq $logLevel "WARN" -}}
1
  {{- else if eq $logLevel "DEBUG" -}}
4
  {{- else if eq $logLevel "TRACE" -}}
5
  {{- else -}}
2
  {{- end -}}
{{- end }}

{{- /*
The client identity tlshd presents on mounts with xprtsec=mtls: the certificate of
tlsParameters.mtls when both its certificate and key are set, the one the hook issues
otherwise. Each helper renders PEM text, empty when there is nothing to render.
*/ -}}
{{- define "csi_nfs_client_cert" -}}
{{- $tlsParameters := .Values.csiNfs.tlsParameters | default dict -}}
{{- $mtls := get $tlsParameters "mtls" | default dict -}}
{{- if and $mtls.clientCert $mtls.clientKey -}}
{{- .Values.csiNfs.internal.userClientTLS.crt | default "" -}}
{{- else -}}
{{- .Values.csiNfs.internal.clientTLS.crt | default "" -}}
{{- end -}}
{{- end -}}

{{- define "csi_nfs_client_key" -}}
{{- $tlsParameters := .Values.csiNfs.tlsParameters | default dict -}}
{{- $mtls := get $tlsParameters "mtls" | default dict -}}
{{- if and $mtls.clientCert $mtls.clientKey -}}
{{- .Values.csiNfs.internal.userClientTLS.key | default "" -}}
{{- else -}}
{{- .Values.csiNfs.internal.clientTLS.key | default "" -}}
{{- end -}}
{{- end -}}

{{- define "csi_nfs_client_ca" -}}
{{- $tlsParameters := .Values.csiNfs.tlsParameters | default dict -}}
{{- $mtls := get $tlsParameters "mtls" | default dict -}}
{{- if and $mtls.clientCert $mtls.clientKey -}}
{{- if $mtls.clientCA }}{{ $mtls.clientCA | b64dec }}{{ end -}}
{{- else -}}
{{- .Values.csiNfs.internal.clientTLS.ca | default "" -}}
{{- end -}}
{{- end -}}

{{- /*
Bashible runs the steps of a node only when their content changes, and the csi-nfs node
label is not a part of it. A node that gets the label later would stay without rpcbind,
which Deckhouse stops on every full run (012_security.sh), and csi-node would wait for it
forever. So a node without the label watches for it and then has bashible run its steps.

Systemd fires this timer and the one of bashible at the same moment, so the watch waits for
the lock: giving up at once would mean giving up every time. The run it waited for may have
removed the watch, and then there is nothing left to do.
*/ -}}
{{- define "csi_nfs_watch_node_label" -}}
cat > /var/lib/bashible/csi-nfs-node-watch.sh <<"WATCH"
set -Eeuo pipefail
export PATH="/opt/deckhouse/bin:$PATH"

labeled=$(kubectl --request-timeout=20s --kubeconfig /etc/kubernetes/kubelet.conf get node "$(hostname)" -o json | jq '.metadata.labels | has("storage.deckhouse.io/csi-nfs-node")')

exec 9>/var/lock/bashible
flock -w 20 9 || exit 0
[[ -f /etc/systemd/system/d8-csi-nfs-node-watch.timer ]] || exit 0

if ! compgen -G "/var/lib/bashible/bundle_steps/*nfs-common-install-*" >/dev/null; then
  systemctl disable --now d8-csi-nfs-node-watch.timer
  rm -f /etc/systemd/system/d8-csi-nfs-node-watch.{service,timer} /var/lib/bashible/csi-nfs-node-watch.sh
  systemctl daemon-reload
  exit 0
fi

if [[ "$labeled" == "true" ]]; then
  rm -f /var/lib/bashible/configuration_checksum
fi
WATCH
cat > /etc/systemd/system/d8-csi-nfs-node-watch.service <<"UNIT"
[Unit]
Description=Configure the node for csi-nfs once it gets the csi-nfs node label

[Service]
Type=oneshot
TimeoutStartSec=45s
ExecStart=/bin/bash /var/lib/bashible/csi-nfs-node-watch.sh
UNIT
cat > /etc/systemd/system/d8-csi-nfs-node-watch.timer <<"UNIT"
[Unit]
Description=Configure the node for csi-nfs once it gets the csi-nfs node label

[Timer]
OnBootSec=1min
OnUnitActiveSec=1min

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now d8-csi-nfs-node-watch.timer
{{- end }}

{{- define "csi_nfs_unwatch_node_label" -}}
if [ -f /etc/systemd/system/d8-csi-nfs-node-watch.timer ]; then
  systemctl disable --now d8-csi-nfs-node-watch.timer
  rm -f /etc/systemd/system/d8-csi-nfs-node-watch.{service,timer} /var/lib/bashible/csi-nfs-node-watch.sh
  systemctl daemon-reload
fi
{{- end }}
