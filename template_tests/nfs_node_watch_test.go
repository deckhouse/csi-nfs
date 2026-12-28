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
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	"sigs.k8s.io/yaml"
)

var nfsInstallBundles = []string{"altlinux", "centos", "debian"}

// renderNFSInstallStep returns the bashible step that installs the NFSv3 userspace.
func renderNFSInstallStep(t *testing.T, bundle string) string {
	t.Helper()
	c, err := loader.LoadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	name := "templates/nodegroupconfiguration-nfs-common-install-" + bundle + ".yaml"
	for _, f := range c.Templates {
		if !strings.HasPrefix(f.Name, "templates/_") && f.Name != name {
			f.Data = nil
		}
	}
	registry := object{"base": "registry.example.com/deckhouse", "dockercfg": "e30="}
	values, err := chartutil.ToRenderValues(c, object{
		"global": object{
			"discovery":      object{"apiVersions": []any{"deckhouse.io/v1alpha1/NodeGroupConfiguration"}},
			"enabledModules": []any{},
			"modulesImages": object{"registry": registry, "digests": object{
				"csiNfs": object{"nfsTools": "sha256:" + strings.Repeat("0", 64)},
			}},
		},
		"csiNfs": object{"registry": registry, "v3support": true, "internal": object{}},
	}, chartutil.ReleaseOptions{Name: c.Name(), Namespace: "d8-system", IsInstall: true}, chartutil.DefaultCapabilities)
	if err != nil {
		t.Fatal(err)
	}
	files, err := engine.Render(c, values)
	if err != nil {
		t.Fatal(err)
	}
	var o object
	if err := yaml.Unmarshal([]byte(files[c.Name()+"/"+name]), &o); err != nil {
		t.Fatal(err)
	}
	return o["spec"].(object)["content"].(string)
}

// host is a directory that stands in for the root of a node.
type host struct {
	t    *testing.T
	root string
}

func newHost(t *testing.T, labeled bool) host {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "flock"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	h := host{t: t, root: t.TempDir()}
	for _, dir := range []string{"var/lib/bashible/bundle_steps", "var/lock", "etc/systemd/system", "opt/deckhouse/bin"} {
		if err := os.MkdirAll(filepath.Join(h.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.write("var/lib/bashible/configuration_checksum", "sum")
	h.write("var/lib/bashible/bundle_steps/098_nfs-common-install-debian.sh", "")
	h.write("opt/deckhouse/bin/systemctl", "#!/bin/sh\necho \"$@\" >> "+h.root+"/systemctl.log\n")
	h.setLabel(labeled)
	return h
}

func (h host) write(path, content string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.root, path), []byte(content), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func (h host) setLabel(labeled bool) {
	labels := `{"a":"b"}`
	if labeled {
		labels = `{"storage.deckhouse.io/csi-nfs-node":""}`
	}
	h.write("opt/deckhouse/bin/kubectl", "#!/bin/sh\necho '{\"metadata\":{\"labels\":"+labels+"}}'\n")
}

func (h host) exists(path string) bool {
	_, err := os.Stat(filepath.Join(h.root, path))
	return err == nil
}

// run executes a script the way bashible does, inside the directory of the host.
func (h host) run(script string) {
	h.t.Helper()
	for _, dir := range []string{"/var/lib/", "/var/lock/", "/etc/systemd/", "/opt/deckhouse/"} {
		script = strings.ReplaceAll(script, dir, h.root+dir)
	}
	prelude := "export PATH=" + h.root + "/opt/deckhouse/bin:$PATH\n" +
		"bb-kubectl() { kubectl \"$@\"; }; bb-log-info() { :; }; bb-package-module-install() { :; }\n"
	if out, err := exec.Command("bash", "-eEo", "pipefail", "-c", prelude+script).CombinedOutput(); err != nil {
		h.t.Fatalf("%v\n%s", err, out)
	}
}

func (h host) runWatch() {
	h.t.Helper()
	out, err := exec.Command("bash", filepath.Join(h.root, "var/lib/bashible/csi-nfs-node-watch.sh")).CombinedOutput()
	if err != nil {
		h.t.Fatalf("%v\n%s", err, out)
	}
}

// runWatchDuringBashible starts the watch while bashible holds its lock, which is what the
// timers of the two do on a node, and calls atEnd right before bashible finishes.
func (h host) runWatchDuringBashible(atEnd func()) {
	h.t.Helper()
	lock, err := os.Create(filepath.Join(h.root, "var/lock/bashible"))
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	running := exec.Command("flock", "3")
	running.ExtraFiles = []*os.File{lock}
	if err := running.Run(); err != nil {
		h.t.Fatal(err)
	}

	var out bytes.Buffer
	watch := exec.Command("bash", filepath.Join(h.root, "var/lib/bashible/csi-nfs-node-watch.sh"))
	watch.Stdout, watch.Stderr = &out, &out
	if err := watch.Start(); err != nil {
		h.t.Fatal(err)
	}
	time.Sleep(time.Second)
	atEnd()
	if err := lock.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := watch.Wait(); err != nil {
		h.t.Fatalf("%v\n%s", err, out.String())
	}
}

const (
	watchTimer    = "etc/systemd/system/d8-csi-nfs-node-watch.timer"
	watchService  = "etc/systemd/system/d8-csi-nfs-node-watch.service"
	checksumFile  = "var/lib/bashible/configuration_checksum"
	installedStep = "var/lib/bashible/bundle_steps/098_nfs-common-install-debian.sh"
)

func TestNodeOutsideCSINFSConvergesOnceItGetsTheLabel(t *testing.T) {
	for _, bundle := range nfsInstallBundles {
		t.Run(bundle, func(t *testing.T) {
			step := renderNFSInstallStep(t, bundle)
			h := newHost(t, false)
			h.run(step)
			if !h.exists(watchTimer) || !h.exists(watchService) {
				t.Fatal("a node without the label does not watch for it")
			}

			h.runWatch()
			if !h.exists(checksumFile) {
				t.Error("bashible is made to run on a node that is still not a csi-nfs node")
			}

			h.setLabel(true)
			h.runWatchDuringBashible(func() {
				if !h.exists(checksumFile) {
					t.Error("the checksum is removed under a running bashible, which writes it back at the end")
				}
			})
			if h.exists(checksumFile) {
				t.Error("the node got the label and bashible is not made to run")
			}
		})
	}
}

// A oneshot service has no start timeout by default, and its timer does not start it again
// while it runs: one request that hangs would end the watch.
func TestNodeWatchOutlivesAnAPIFailure(t *testing.T) {
	h := newHost(t, false)
	h.run(renderNFSInstallStep(t, "debian"))

	unit, err := os.ReadFile(filepath.Join(h.root, watchService))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nTimeoutStartSec=") {
		t.Errorf("the service may run forever:\n%s", unit)
	}

	h.write("opt/deckhouse/bin/kubectl", "#!/bin/sh\nexit 1\n")
	if err := exec.Command("bash", filepath.Join(h.root, "var/lib/bashible/csi-nfs-node-watch.sh")).Run(); err == nil {
		t.Error("a failed request is not reported")
	}
	if !h.exists(checksumFile) || !h.exists(watchTimer) {
		t.Error("a failed request is taken for an answer about the label")
	}

	h.setLabel(true)
	h.runWatch()
	if h.exists(checksumFile) {
		t.Error("the watch does not recover after a failed request")
	}
}

func TestNodeWatchRemovesItself(t *testing.T) {
	step := renderNFSInstallStep(t, "debian")
	watching := func(t *testing.T) host {
		h := newHost(t, false)
		h.run(step)
		return h
	}
	gone := func(t *testing.T, h host) {
		t.Helper()
		if h.exists(watchTimer) || h.exists(watchService) || h.exists("var/lib/bashible/csi-nfs-node-watch.sh") {
			t.Error("the watch is left on the node")
		}
	}
	t.Run("on a csi-nfs node", func(t *testing.T) {
		h := watching(t)
		_, unwatch, found := strings.Cut(step, "if [ -f /etc/systemd/system/d8-csi-nfs-node-watch.timer ]")
		if !found {
			t.Fatal("the step does not remove the watch")
		}
		h.run("if [ -f /etc/systemd/system/d8-csi-nfs-node-watch.timer ]" + unwatch)
		gone(t, h)
	})
	t.Run("by the bashible run the watch waits for", func(t *testing.T) {
		h := watching(t)
		h.setLabel(true)
		h.runWatchDuringBashible(func() {
			if err := os.Remove(filepath.Join(h.root, watchTimer)); err != nil {
				t.Fatal(err)
			}
		})
		if !h.exists(checksumFile) {
			t.Error("bashible is made to configure a node it has just configured")
		}
	})
	t.Run("without the step of the module", func(t *testing.T) {
		h := watching(t)
		if err := os.Remove(filepath.Join(h.root, installedStep)); err != nil {
			t.Fatal(err)
		}
		h.runWatch()
		gone(t, h)
		if !h.exists(checksumFile) {
			t.Error("bashible is made to run without the module")
		}
	})
}
