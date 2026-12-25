/*
Copyright 2025 Flant JSC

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

package config

import (
	"log"
	"os"
	"strings"
	"time"

	"github.com/deckhouse/sds-common-lib/logger"
)

const (
	ControllerNamespaceEnv               = "CONTROLLER_NAMESPACE"
	ModuleV2EnabledEnv                   = "MODULE_V2_ENABLED"
	NFSv3SupportEnv                      = "NFS_V3_SUPPORT"
	HardcodedControllerNS                = "d8-csi-nfs"
	ControllerName                       = "d8-controller"
	DefaultHealthProbeBindAddressEnvName = "HEALTH_PROBE_BIND_ADDRESS"
	DefaultHealthProbeBindAddress        = ":8081"
	MetricsBindAddressEnvName            = "METRICS_BIND_ADDRESS"
	// Loopback, not ":4223": a wildcard bind would answer unauthenticated on the pod IP.
	DefaultMetricsBindAddress          = "127.0.0.1:4223"
	DefaultRequeueStorageClassInterval = 10
	// DefaultRequeueStorageClassInUseInterval is the requeue interval while a
	// StorageClass delete or recreate is held back by a PersistentVolume or an
	// unbound PersistentVolumeClaim still using it. Nothing but this timer
	// notices that dependent going away, and RequeueStorageClassInterval would
	// otherwise re-list PVs and PVCs cluster-wide every few seconds for as long
	// as the volume stays in use.
	DefaultRequeueStorageClassInUseInterval = 60
	DefaultRequeueModuleConfigInterval      = 10
	CsiNfsModuleName                        = "csi-nfs"
	DefaultRequeueNodeSelectorInterval      = 10
	ConfigSecretName                        = "d8-csi-nfs-controller-config"
	// StorageClassLabelIgnoredPrefixesEnvName carries a comma-separated list of label-key
	// prefixes whose matching labels MUST NOT be propagated from an NFSStorageClass to
	// the managed Kubernetes StorageClass.
	StorageClassLabelIgnoredPrefixesEnvName = "STORAGE_CLASS_LABEL_IGNORED_PREFIXES"
)

type Options struct {
	Loglevel                    logger.Verbosity
	RequeueStorageClassInterval time.Duration
	// RequeueStorageClassInUseInterval is used instead of RequeueStorageClassInterval
	// when a StorageClass delete or recreate is held back by a PersistentVolume or an
	// unbound PersistentVolumeClaim still using it.
	RequeueStorageClassInUseInterval time.Duration
	RequeueModuleConfigInterval      time.Duration
	RequeueNodeSelectorInterval      time.Duration
	ConfigSecretName                 string
	HealthProbeBindAddress           string
	// MetricsBindAddress is where the controller serves /metrics. Empty disables
	// serving them altogether, which is a legitimate configuration rather than a
	// misconfiguration: a port nobody scrapes is a port nobody has to reason about.
	MetricsBindAddress  string
	ControllerNamespace string
	CsiNfsModuleName    string
	ModuleV2Enabled     bool
	// NFSv3Support mirrors the v3support setting of the module: the nodes it
	// serves then need rpcbind and rpc.statd.
	NFSv3Support bool
	// StorageClassLabelIgnoredPrefixes is the union of a system (hardcoded in Helm
	// internal values) and a user-configured (ModuleConfig) list of label-key prefixes.
	// Labels on an NFSStorageClass whose keys start with any of these prefixes are
	// NOT propagated to the managed Kubernetes StorageClass.
	StorageClassLabelIgnoredPrefixes []string
}

func NewConfig() *Options {
	var opts Options

	opts.Loglevel = logger.VerbosityFromEnv(logger.InfoLevel)

	opts.HealthProbeBindAddress = os.Getenv(DefaultHealthProbeBindAddressEnvName)
	if opts.HealthProbeBindAddress == "" {
		opts.HealthProbeBindAddress = DefaultHealthProbeBindAddress
	}

	opts.MetricsBindAddress = os.Getenv(MetricsBindAddressEnvName)
	if opts.MetricsBindAddress == "" {
		opts.MetricsBindAddress = DefaultMetricsBindAddress
	}

	opts.ControllerNamespace = os.Getenv(ControllerNamespaceEnv)
	if opts.ControllerNamespace == "" {
		namespace, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
		if err != nil {
			log.Printf("Failed to get namespace from filesystem: %v", err)
			log.Printf("Using hardcoded namespace: %s", HardcodedControllerNS)
			opts.ControllerNamespace = HardcodedControllerNS
		} else {
			log.Printf("Got namespace from filesystem: %s", string(namespace))
			opts.ControllerNamespace = string(namespace)
		}
	}

	opts.RequeueStorageClassInterval = DefaultRequeueStorageClassInterval
	opts.RequeueStorageClassInUseInterval = DefaultRequeueStorageClassInUseInterval
	opts.RequeueModuleConfigInterval = DefaultRequeueModuleConfigInterval

	opts.CsiNfsModuleName = CsiNfsModuleName
	opts.ModuleV2Enabled = os.Getenv(ModuleV2EnabledEnv) == "true"
	opts.NFSv3Support = os.Getenv(NFSv3SupportEnv) == "true"
	opts.RequeueNodeSelectorInterval = DefaultRequeueNodeSelectorInterval
	opts.ConfigSecretName = ConfigSecretName

	opts.StorageClassLabelIgnoredPrefixes = parseStorageClassLabelIgnoredPrefixes(os.Getenv(StorageClassLabelIgnoredPrefixesEnvName))

	return &opts
}

// parseStorageClassLabelIgnoredPrefixes parses a comma-separated env var value into
// a slice of non-empty, trimmed prefixes. Whitespace and empty entries are skipped so
// that a stray comma cannot match every label key via HasPrefix("", ...).
func parseStorageClassLabelIgnoredPrefixes(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

type CSINFSControllerConfig struct {
	NodeSelector map[string]string `yaml:"nodeSelector"`
}
