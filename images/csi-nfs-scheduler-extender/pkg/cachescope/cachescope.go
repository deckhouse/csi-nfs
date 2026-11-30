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

package cachescope

import (
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	annotationStorageProvisioner     = "volume.kubernetes.io/storage-provisioner"
	annotationBetaStorageProvisioner = "volume.beta.kubernetes.io/storage-provisioner"
)

func ByObject() map[client.Object]crcache.ByObject {
	node := &metav1.PartialObjectMetadata{}
	node.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Node"))
	return map[client.Object]crcache.ByObject{
		&corev1.PersistentVolumeClaim{}: {Transform: TrimPersistentVolumeClaim},
		&storagev1.StorageClass{}:       {Transform: TrimStorageClass},
		node:                            {Transform: TrimNodeMetadata},
	}
}

func TrimPersistentVolumeClaim(obj any) (any, error) {
	pvc, ok := obj.(*corev1.PersistentVolumeClaim)
	if !ok {
		return stripManagedFields(obj)
	}
	out := &corev1.PersistentVolumeClaim{
		TypeMeta: pvc.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{
			Name:            pvc.Name,
			Namespace:       pvc.Namespace,
			UID:             pvc.UID,
			ResourceVersion: pvc.ResourceVersion,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: pvc.Spec.StorageClassName,
			VolumeName:       pvc.Spec.VolumeName,
		},
	}
	for _, key := range []string{annotationStorageProvisioner, annotationBetaStorageProvisioner} {
		if value, found := pvc.Annotations[key]; found {
			if out.Annotations == nil {
				out.Annotations = make(map[string]string, 2)
			}
			out.Annotations[key] = value
		}
	}
	return out, nil
}

func TrimStorageClass(obj any) (any, error) {
	sc, ok := obj.(*storagev1.StorageClass)
	if !ok {
		return stripManagedFields(obj)
	}
	return &storagev1.StorageClass{
		TypeMeta: sc.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{
			Name:            sc.Name,
			UID:             sc.UID,
			ResourceVersion: sc.ResourceVersion,
		},
		Provisioner: sc.Provisioner,
	}, nil
}

func TrimNodeMetadata(obj any) (any, error) {
	accessor, err := meta.Accessor(obj)
	if err != nil {
		return obj, nil
	}
	if accessor.GetManagedFields() != nil {
		accessor.SetManagedFields(nil)
	}
	accessor.SetAnnotations(nil)
	return obj, nil
}

func stripManagedFields(obj any) (any, error) {
	return crcache.TransformStripManagedFields()(obj)
}
