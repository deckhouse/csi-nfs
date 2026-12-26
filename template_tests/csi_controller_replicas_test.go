/*
Copyright 2026 Flant JSC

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

package templatetests

import (
	"reflect"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	"helm.sh/helm/v3/pkg/releaseutil"
	"sigs.k8s.io/yaml"
)

type object = map[string]any

func renderCSIController(t *testing.T, highAvailability bool, internal object) object {
	t.Helper()
	c, err := loader.LoadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range c.Templates {
		if !strings.HasPrefix(f.Name, "templates/_") && f.Name != "templates/csi/controller.yaml" {
			f.Data = nil
		}
	}
	images := object{}
	for _, name := range []string{"csiNfs", "rootSquashProbe", "waitRpcbind", "kmod"} {
		images[name] = "sha256:" + strings.Repeat("0", 64)
	}
	sidecars := object{}
	for _, name := range []string{"csiExternalProvisioner", "csiExternalAttacher", "csiExternalResizer", "csiExternalSnapshotter", "csiLivenessprobe", "csiNodeDriverRegistrar"} {
		for _, version := range []string{"131", "132", "133", "134", "135"} {
			sidecars[name+version] = "sha256:" + strings.Repeat("0", 64)
		}
	}
	registry := object{"base": "registry.example.com/deckhouse", "dockercfg": "e30="}
	values, err := chartutil.ToRenderValues(c, object{
		"global": object{
			"deckhouseVersion": "1.80.0",
			"highAvailability": highAvailability,
			"discovery": object{
				"apiVersions": []any{}, "clusterMasterCount": 3, "d8SpecificNodeCountByRole": object{},
				"kubernetesVersion": "1.34.3",
			},
			"enabledModules": []any{"vertical-pod-autoscaler"},
			"modules":        object{"placement": object{}},
			"modulesImages":  object{"registry": registry, "digests": object{"common": sidecars, "csiNfs": images}},
		},
		"csiNfs": object{"registry": registry, "logLevel": "INFO", "internal": internal},
	}, chartutil.ReleaseOptions{Name: c.Name(), Namespace: "d8-system", IsInstall: true}, chartutil.DefaultCapabilities)
	if err != nil {
		t.Fatal(err)
	}
	files, err := engine.Render(c, values)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range files {
		for _, manifest := range releaseutil.SplitManifests(content) {
			var o object
			if err := yaml.Unmarshal([]byte(manifest), &o); err != nil {
				t.Fatalf("%v\n%s", err, manifest)
			}
			if o["kind"] == "Deployment" {
				return o["spec"].(object)
			}
		}
	}
	t.Fatal("no csi-controller Deployment")
	return nil
}

func TestCSIControllerRolloutFitsTheNodes(t *testing.T) {
	enough := renderCSIController(t, true, object{})
	for name, tt := range map[string]struct {
		internal       object
		replicas       float64
		maxUnavailable float64
	}{
		"enough nodes":  {object{}, 2, 1},
		"single node":   {object{"csiControllerSingleNode": true}, 1, 1},
		"lack of nodes": {object{"csiControllerLacksNodes": true}, 2, 2},
	} {
		t.Run(name, func(t *testing.T) {
			spec := renderCSIController(t, true, tt.internal)
			rollingUpdate := spec["strategy"].(object)["rollingUpdate"].(object)
			if spec["replicas"] != tt.replicas || rollingUpdate["maxUnavailable"] != tt.maxUnavailable || rollingUpdate["maxSurge"] != float64(0) {
				t.Errorf("replicas %v, strategy %v", spec["replicas"], spec["strategy"])
			}
			if !reflect.DeepEqual(spec["template"], enough["template"]) {
				t.Error("the pod template depends on the nodes, so a node that comes or goes restarts csi-controller")
			}
			if spec := renderCSIController(t, false, tt.internal); spec["replicas"] != float64(1) {
				t.Errorf("without high availability: replicas = %v, want 1", spec["replicas"])
			}
		})
	}
}
