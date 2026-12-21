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

package controller

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/deckhouse/csi-nfs/images/controller/pkg/config"
	d8commonapi "github.com/deckhouse/sds-common-lib/api/v1alpha1"
)

func TestRuntimeSettingsLegacyModuleConfig(t *testing.T) {
	scheme := publisherScheme(t)
	expected := map[string]interface{}{"tlsParameters": map[string]interface{}{"ca": "legacy-ca"}}
	moduleConfig := &d8commonapi.ModuleConfig{}
	moduleConfig.Name = config.CsiNfsModuleName
	moduleConfig.Spec.Settings = d8commonapi.SettingsValues(expected)
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(moduleConfig).Build()

	got, err := runtimeSettings(context.Background(), reader, config.Options{CsiNfsModuleName: config.CsiNfsModuleName})
	if err != nil {
		t.Fatalf("runtimeSettings: %v", err)
	}
	if got.Name != config.CsiNfsModuleName || got.Spec.Settings["tlsParameters"].(map[string]interface{})["ca"] != "legacy-ca" {
		t.Fatalf("unexpected legacy settings: %#v", got)
	}
}

func TestRuntimeSettingsModuleV2(t *testing.T) {
	scheme := publisherScheme(t)
	module := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1beta1", "kind": "Module",
		"metadata": map[string]interface{}{"name": config.CsiNfsModuleName, "uid": "module-v2", "generation": int64(3)},
		"spec": map[string]interface{}{"settings": map[string]interface{}{
			"tlsParameters": map[string]interface{}{"ca": "module-ca"},
		}},
	}}
	module.SetGroupVersionKind(schema.GroupVersionKind{Group: "deckhouse.io", Version: "v1beta1", Kind: "Module"})
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(module).Build()

	got, err := runtimeSettings(context.Background(), reader, config.Options{CsiNfsModuleName: config.CsiNfsModuleName, ModuleV2Enabled: true})
	if err != nil {
		t.Fatalf("runtimeSettings: %v", err)
	}
	if got.Name != config.CsiNfsModuleName || got.UID != "module-v2" || got.Spec.Settings["tlsParameters"].(map[string]interface{})["ca"] != "module-ca" {
		t.Fatalf("unexpected v2 settings: %#v", got)
	}
}

func TestRuntimeSettingsV2DoesNotFallbackToModuleConfig(t *testing.T) {
	scheme := publisherScheme(t)
	moduleConfig := &d8commonapi.ModuleConfig{}
	moduleConfig.Name = config.CsiNfsModuleName
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(moduleConfig).Build()

	_, err := runtimeSettings(context.Background(), reader, config.Options{CsiNfsModuleName: config.CsiNfsModuleName, ModuleV2Enabled: true})
	if err == nil || !strings.Contains(err.Error(), "getting Module/csi-nfs") {
		t.Fatalf("expected missing Module error, got %v", err)
	}
}

func TestRuntimeSettingsV2RejectsMalformedSettings(t *testing.T) {
	scheme := publisherScheme(t)
	module := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "deckhouse.io/v1beta1", "kind": "Module",
		"metadata": map[string]interface{}{"name": config.CsiNfsModuleName},
		"spec":     map[string]interface{}{"settings": "not-a-map"},
	}}
	module.SetGroupVersionKind(schema.GroupVersionKind{Group: "deckhouse.io", Version: "v1beta1", Kind: "Module"})
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(module).Build()

	_, err := runtimeSettings(context.Background(), reader, config.Options{CsiNfsModuleName: config.CsiNfsModuleName, ModuleV2Enabled: true})
	if err == nil || !strings.Contains(err.Error(), "reading Module/csi-nfs settings") {
		t.Fatalf("expected malformed settings error, got %v", err)
	}
}
