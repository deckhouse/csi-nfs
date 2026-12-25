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

package main

import (
	"github.com/deckhouse/module-sdk/pkg/app"

	_ "github.com/deckhouse/csi-nfs/hooks/go/030-remove-finalizers-on-module-delete"
	_ "github.com/deckhouse/csi-nfs/hooks/go/035-remove-node-labels-on-module-delete"
	_ "github.com/deckhouse/csi-nfs/hooks/go/070-generate-certs"
	_ "github.com/deckhouse/csi-nfs/hooks/go/080-scheduler-extender-enabler"
	_ "github.com/deckhouse/csi-nfs/hooks/go/085-csi-controller-single-node"
	_ "github.com/deckhouse/csi-nfs/hooks/go/090-tls-ca-bundle"
	_ "github.com/deckhouse/csi-nfs/hooks/go/100-tls-client-identity"
)

func main() {
	app.Run()
}
