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

package controller

import (
	"context"
	"fmt"
	"reflect"
	"time"

	storagev1 "k8s.io/api/storage/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	"github.com/deckhouse/csi-nfs/images/controller/pkg/config"
	commonvalidating "github.com/deckhouse/csi-nfs/lib/go/common/pkg/validating"
	d8commonapi "github.com/deckhouse/sds-common-lib/api/v1alpha1"
	"github.com/deckhouse/sds-common-lib/logger"
)

const (
	ModuleConfigCtrlName          = "module-config-csi-nfs-controller"
	doesNotMatchModuleConfigLabel = "storage.deckhouse.io/does-not-match-moduleconfig"
)

func RunModuleConfigWatcherController(
	mgr manager.Manager,
	cfg config.Options,
	log logger.Logger,
) (controller.Controller, error) {
	if cfg.ModuleV2Enabled {
		return runModuleRuntimeSettingsWatcherController(mgr, cfg, log)
	}

	cl := mgr.GetClient()
	err := d8commonapi.AddToScheme(mgr.GetScheme())
	if err != nil {
		log.Error("unable to run watcher controller: unable to add scheme", logger.Err(err))
		return nil, err
	}

	c, err := controller.New(ModuleConfigCtrlName, mgr, controller.Options{
		Reconciler: reconcile.Func(func(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
			log := log.Named("ModuleConfigReconciler")

			log.Info(fmt.Sprintf("starts Reconcile for the ModuleConfig %q", request.Name))
			mc := &d8commonapi.ModuleConfig{}
			err := cl.Get(ctx, request.NamespacedName, mc)
			if err != nil && !k8serr.IsNotFound(err) {
				log.Error(fmt.Sprintf("unable to get ModuleConfig, name: %s", request.Name), logger.Err(err))
				return reconcile.Result{}, err
			}

			if mc.Name == "" {
				log.Info(fmt.Sprintf("seems like the ModuleConfig for the request %s was deleted. Reconcile retrying will stop.", request.Name))
				return reconcile.Result{}, nil
			}

			if mc.DeletionTimestamp != nil {
				log.Debug(fmt.Sprintf("reconcile operation for ModuleConfig %s: Delete", mc.Name))
			} else {
				nscList := &v1alpha1.NFSStorageClassList{}
				err = cl.List(ctx, nscList)
				if err != nil {
					log.Error("unable to list NFSStorage Classes", logger.Err(err))
					return reconcile.Result{}, err
				}

				alertMap := validateModuleConfig(log, mc, nscList)

				scList := &storagev1.StorageClassList{}
				err = cl.List(ctx, scList)
				if err != nil {
					log.Error("unable to list Storage Classes", logger.Err(err))
					return reconcile.Result{}, err
				}

				shouldRequeue, err := RunModuleConfigEventReconcile(ctx, cl, log, nscList, alertMap, scList)
				if err != nil {
					log.Error(fmt.Sprintf("an error occurred while reconciles the ModuleConfig, name: %s", mc.Name), logger.Err(err))
				}

				if shouldRequeue {
					log.Warn(fmt.Sprintf("reconciler will requeue the request, name: %s", request.Name))
					return reconcile.Result{
						RequeueAfter: cfg.RequeueModuleConfigInterval * time.Second,
					}, nil
				}
			}

			log.Info(fmt.Sprintf("ends Reconcile for the ModuleConfig %q", request.Name))
			return reconcile.Result{}, nil
		}),
	})
	if err != nil {
		log.Error("unable to create controller", logger.Err(err))
		return nil, err
	}

	err = c.Watch(
		source.Kind(
			mgr.GetCache(),
			&d8commonapi.ModuleConfig{},
			handler.TypedFuncs[*d8commonapi.ModuleConfig, reconcile.Request]{
				CreateFunc: func(
					_ context.Context,
					e event.TypedCreateEvent[*d8commonapi.ModuleConfig],
					q workqueue.TypedRateLimitingInterface[reconcile.Request],
				) {
					// we only process our ModuleConfig
					if e.Object.GetName() != cfg.CsiNfsModuleName {
						return
					}

					log.Named("CreateFunc").Info(fmt.Sprintf("get event for ModuleConfig %q. Add to the queue", e.Object.GetName()))
					request := reconcile.Request{NamespacedName: types.NamespacedName{Namespace: e.Object.GetNamespace(), Name: e.Object.GetName()}}
					q.Add(request)
				},
				UpdateFunc: func(
					_ context.Context,
					e event.TypedUpdateEvent[*d8commonapi.ModuleConfig],
					q workqueue.TypedRateLimitingInterface[reconcile.Request],
				) {
					log := log.Named("UpdateFunc")

					// we only process our ModuleConfig
					if e.ObjectNew.GetName() != cfg.CsiNfsModuleName {
						return
					}

					log.Info(fmt.Sprintf("get event for ModuleConfig %q. Check if it should be reconciled", e.ObjectNew.GetName()))

					oldMC := e.ObjectOld
					newMC := e.ObjectNew

					if reflect.DeepEqual(oldMC.Spec, newMC.Spec) && newMC.DeletionTimestamp == nil {
						log.Info(fmt.Sprintf("an update event for the ModuleConfig %s has no Spec field updates. It will not be reconciled", newMC.Name))
						return
					}

					log.Info(fmt.Sprintf("the ModuleConfig %q will be reconciled. Add to the queue", newMC.Name))
					request := reconcile.Request{NamespacedName: types.NamespacedName{Namespace: newMC.Namespace, Name: newMC.Name}}
					q.Add(request)
				},
			},
		),
	)
	if err != nil {
		log.Error("unable to watch the events", logger.Err(err))
		return nil, err
	}

	return c, nil
}

func runModuleRuntimeSettingsWatcherController(
	mgr manager.Manager,
	cfg config.Options,
	log logger.Logger,
) (controller.Controller, error) {
	cl := mgr.GetClient()
	module := &unstructured.Unstructured{}
	module.SetGroupVersionKind(schema.GroupVersionKind{Group: "deckhouse.io", Version: "v1beta1", Kind: "Module"})

	c, err := controller.New(ModuleConfigCtrlName, mgr, controller.Options{
		Reconciler: reconcile.Func(func(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
			mc, err := runtimeSettings(ctx, cl, cfg)
			if err != nil {
				if k8serr.IsNotFound(err) {
					return reconcile.Result{}, nil
				}
				return reconcile.Result{}, err
			}
			return reconcileModuleConfig(ctx, cl, cfg, log, mc)
		}),
	})
	if err != nil {
		return nil, err
	}
	err = c.Watch(
		source.Kind(
			mgr.GetCache(),
			module,
			handler.TypedFuncs[*unstructured.Unstructured, reconcile.Request]{
				CreateFunc: func(_ context.Context, e event.TypedCreateEvent[*unstructured.Unstructured], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
					if e.Object.GetName() == cfg.CsiNfsModuleName {
						q.Add(reconcile.Request{NamespacedName: types.NamespacedName{Name: e.Object.GetName()}})
					}
				},
				UpdateFunc: func(_ context.Context, e event.TypedUpdateEvent[*unstructured.Unstructured], q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
					if e.ObjectNew.GetName() != cfg.CsiNfsModuleName || reflect.DeepEqual(e.ObjectOld.Object["spec"], e.ObjectNew.Object["spec"]) {
						return
					}
					q.Add(reconcile.Request{NamespacedName: types.NamespacedName{Name: e.ObjectNew.GetName()}})
				},
			},
		),
	)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func moduleAsModuleConfig(module *unstructured.Unstructured) (*d8commonapi.ModuleConfig, error) {
	settings, found, err := unstructured.NestedMap(module.Object, "spec", "settings")
	if err != nil {
		return nil, fmt.Errorf("reading Module/%s settings: %w", module.GetName(), err)
	}
	mc := &d8commonapi.ModuleConfig{ObjectMeta: metav1.ObjectMeta{
		Name: module.GetName(), Namespace: module.GetNamespace(), UID: module.GetUID(), Generation: module.GetGeneration(),
		DeletionTimestamp: module.GetDeletionTimestamp(),
	}}
	if found {
		mc.Spec.Settings = d8commonapi.SettingsValues(settings)
	}
	return mc, nil
}

func runtimeSettings(ctx context.Context, reader client.Reader, cfg config.Options) (*d8commonapi.ModuleConfig, error) {
	if cfg.ModuleV2Enabled {
		module := &unstructured.Unstructured{}
		module.SetGroupVersionKind(schema.GroupVersionKind{Group: "deckhouse.io", Version: "v1beta1", Kind: "Module"})
		if err := reader.Get(ctx, client.ObjectKey{Name: cfg.CsiNfsModuleName}, module); err != nil {
			return nil, fmt.Errorf("getting Module/%s: %w", cfg.CsiNfsModuleName, err)
		}
		return moduleAsModuleConfig(module)
	}

	moduleConfig := &d8commonapi.ModuleConfig{}
	if err := reader.Get(ctx, client.ObjectKey{Name: cfg.CsiNfsModuleName}, moduleConfig); err != nil {
		return nil, fmt.Errorf("getting ModuleConfig/%s: %w", cfg.CsiNfsModuleName, err)
	}
	return moduleConfig, nil
}

func reconcileModuleConfig(
	ctx context.Context,
	cl client.Client,
	cfg config.Options,
	log logger.Logger,
	mc *d8commonapi.ModuleConfig,
) (reconcile.Result, error) {
	if mc.Name == "" || mc.DeletionTimestamp != nil {
		return reconcile.Result{}, nil
	}
	nscList := &v1alpha1.NFSStorageClassList{}
	if err := cl.List(ctx, nscList); err != nil {
		return reconcile.Result{}, err
	}
	alertMap := validateModuleConfig(log, mc, nscList)
	scList := &storagev1.StorageClassList{}
	if err := cl.List(ctx, scList); err != nil {
		return reconcile.Result{}, err
	}
	shouldRequeue, err := RunModuleConfigEventReconcile(ctx, cl, log, nscList, alertMap, scList)
	if err != nil {
		return reconcile.Result{}, err
	}
	if shouldRequeue {
		return reconcile.Result{RequeueAfter: cfg.RequeueModuleConfigInterval * time.Second}, nil
	}
	return reconcile.Result{}, nil
}

func RunModuleConfigEventReconcile(
	ctx context.Context,
	cl client.Client,
	log logger.Logger,
	nscList *v1alpha1.NFSStorageClassList,
	alertMap map[string]string,
	scList *storagev1.StorageClassList,
) (shouldRequeue bool, err error) {
	log = log.Named("RunModuleConfigEventReconcile")

	// working with labels
	for _, nsc := range nscList.Items {
		var sc *storagev1.StorageClass

		for _, s := range scList.Items {
			if s.Name == nsc.Name {
				sc = &s
				break
			}
		}

		if sc == nil {
			err = fmt.Errorf("[RunModuleConfigEventReconcile] no storage class found for the NFSStorageClass, name: %s", nsc.Name)
			return true, err
		}

		var action string
		if _, ok := alertMap[sc.Name]; !ok {
			action = "deleted"

			if sc.Labels == nil {
				continue
			}

			if _, ok := sc.Labels[doesNotMatchModuleConfigLabel]; !ok {
				continue
			}

			delete(sc.Labels, doesNotMatchModuleConfigLabel)
		} else {
			action = "added"

			if sc.Labels == nil {
				sc.Labels = make(map[string]string, 1)
			}

			if _, ok := sc.Labels[doesNotMatchModuleConfigLabel]; ok {
				continue
			}

			sc.Labels[doesNotMatchModuleConfigLabel] = alertMap[sc.Name]
		}

		if err := cl.Update(ctx, sc); err != nil {
			err = fmt.Errorf("[RunModuleConfigEventReconcile] unable to update the StorageClass %s: %w", sc.Name, err)
			return true, err
		}
		log.Debug(fmt.Sprintf("successfully %s the label '%s' to the StorageClass %s", action, doesNotMatchModuleConfigLabel, sc.Name))
	}

	return false, nil
}

func validateModuleConfig(log logger.Logger, mc *d8commonapi.ModuleConfig, nscList *v1alpha1.NFSStorageClassList) map[string]string {
	log = log.Named("validateModuleConfig")

	alertMap := make(map[string]string)
	for _, nsc := range nscList.Items {
		if err := commonvalidating.ValidateNFSStorageClass(mc, &nsc); err != nil {
			log.Warn(fmt.Sprintf("invalid NFSStorageClass (%v)", err))
			alertMap[nsc.Name] = "true"
		}
	}

	return alertMap
}
