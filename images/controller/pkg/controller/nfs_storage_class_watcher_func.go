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
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/go-cmp/cmp"
	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/deckhouse/csi-nfs/api/v1alpha1"
	commonfeature "github.com/deckhouse/csi-nfs/lib/go/common/pkg/feature"
	"github.com/deckhouse/sds-common-lib/conditions"
	"github.com/deckhouse/sds-common-lib/inuse"
	"github.com/deckhouse/sds-common-lib/logger"
)

func reconcileStorageClassCreateFunc(
	ctx context.Context,
	cl client.Client,
	recorder conditions.EventRecorder,
	log logger.Logger,
	newSC *storagev1.StorageClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileStorageClassCreateFunc")

	log.Debug(fmt.Sprintf("starts for StorageClass %q", newSC.Name))
	log.Trace(fmt.Sprintf("storage class: %+v", newSC))

	err := cl.Create(ctx, newSC)
	if err != nil {
		err = fmt.Errorf("[reconcileStorageClassCreateFunc] unable to create a Storage Class %s: %w", newSC.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileStorageClassCreateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("successfully create storage class, name: %s", newSC.Name))

	return false, nil
}

func reconcileStorageClassRecreateFunc(
	ctx context.Context,
	cl client.Client,
	apiReader client.Reader,
	recorder conditions.EventRecorder,
	log logger.Logger,
	oldSC *storagev1.StorageClass,
	newSC *storagev1.StorageClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileStorageClassRecreateFunc")

	log.Info(fmt.Sprintf("starts for NFSStorageClass %q", nsc.Name))

	err := recreateStorageClass(ctx, cl, apiReader, oldSC, newSC)
	if err != nil {
		err = fmt.Errorf("[reconcileStorageClassRecreateFunc] unable to recreate a Storage Class %s: %w", newSC.Name, err)
		conditionReason := conditions.ReasonReconcileFailed
		if inuse.IsInUse(err) {
			conditionReason = conditions.ReasonInUse
		}
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error(), conditionReason)
		if upError != nil {
			upError = fmt.Errorf("[reconcileStorageClassRecreateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("a Storage Class %s was successfully recreated", newSC.Name))

	return false, nil
}

func reconcileStorageClassUpdateFunc(
	ctx context.Context,
	cl client.Client,
	recorder conditions.EventRecorder,
	log logger.Logger,
	oldSC *storagev1.StorageClass,
	newSC *storagev1.StorageClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileStorageClassUpdateFunc")

	log.Info(fmt.Sprintf("starts for NFSStorageClass %q", nsc.Name))

	// Only what may differ on this path is taken from newSC; the rest of the
	// existing object stays as it is. newSC carries only the finalizer of this
	// controller, so the ones others put on the StorageClass are kept here; the
	// annotations are merged by ConfigureStorageClass already.
	sc := oldSC.DeepCopy()
	sc.Labels = newSC.Labels
	sc.Annotations = newSC.Annotations
	sc.MountOptions = newSC.MountOptions
	sc.AllowVolumeExpansion = newSC.AllowVolumeExpansion
	for _, f := range newSC.Finalizers {
		if !slices.Contains(sc.Finalizers, f) {
			sc.Finalizers = append(sc.Finalizers, f)
		}
	}
	err := cl.Update(ctx, sc)
	if err != nil {
		err = fmt.Errorf("[reconcileStorageClassUpdateFunc] unable to update a Storage Class %s: %w", newSC.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileStorageClassUpdateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("successfully updated a Storage Class, name: %s", newSC.Name))

	return false, nil
}

func reconcileStorageClassDeleteFunc(
	ctx context.Context,
	cl client.Client,
	apiReader client.Reader,
	recorder conditions.EventRecorder,
	log logger.Logger,
	oldSC *storagev1.StorageClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileStorageClassDeleteFunc")

	log.Info(fmt.Sprintf("starts for NFSStorageClass %q", nsc.Name))

	if oldSC == nil {
		log.Info(fmt.Sprintf("no storage class found for the NFSStorageClass, name: %s", nsc.Name))
		log.Debug("ends the reconciliation")
		return false, nil
	}

	log.Info(fmt.Sprintf("successfully found a storage class %s for the NFSStorageClass %s", oldSC.Name, nsc.Name))
	log.Trace(fmt.Sprintf("storage class: %+v", oldSC))

	if !slices.Contains(allowedProvisioners, oldSC.Provisioner) {
		log.Info(fmt.Sprintf("the storage class %s provisioner %s does not belong to allowed provisioners: %v. Skip deletion", oldSC.Name, oldSC.Provisioner, allowedProvisioners))
		return false, nil
	}

	err := deleteStorageClass(ctx, cl, apiReader, oldSC)
	if err != nil {
		err = fmt.Errorf("[reconcileStorageClassDeleteFunc] unable to delete a storage class %s: %w", oldSC.Name, err)
		conditionReason := conditions.ReasonReconcileFailed
		if inuse.IsInUse(err) {
			conditionReason = conditions.ReasonInUse
		}
		upErr := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, fmt.Sprintf("Unable to delete a storage class, err: %s", err.Error()), conditionReason)
		if upErr != nil {
			upErr = fmt.Errorf("[reconcileStorageClassDeleteFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upErr)
			err = errors.Join(err, upErr)
		}
		return true, err
	}
	log.Info(fmt.Sprintf("successfully deleted a storage class, name: %s", oldSC.Name))

	log.Debug("ends the reconciliation")
	return false, nil
}

func reconcileSecretCreateFunc(ctx context.Context, cl client.Client, recorder conditions.EventRecorder, log logger.Logger, nsc *v1alpha1.NFSStorageClass, controllerNamespace string) (bool, error) {
	log = log.Named("reconcileSecretCreateFunc")

	log.Debug(fmt.Sprintf("starts for NFSStorageClass %q", nsc.Name))

	newSecret := configureSecret(nsc, controllerNamespace)
	log.Debug(fmt.Sprintf("successfully configurated secret for the NFSStorageClass, name: %s", nsc.Name))
	log.Trace("configured secret", "name", newSecret.Name, "keys", secretKeys(newSecret.Data))

	err := cl.Create(ctx, newSecret)
	if err != nil {
		err = fmt.Errorf("[reconcileSecretCreateFunc] unable to create a Secret %s: %w", newSecret.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileSecretCreateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	return false, nil
}

func reconcileSecretUpdateFunc(ctx context.Context, cl client.Client, recorder conditions.EventRecorder, log logger.Logger, secretList *corev1.SecretList, nsc *v1alpha1.NFSStorageClass, controllerNamespace string) (bool, error) {
	log = log.Named("reconcileSecretUpdateFunc")

	log.Debug(fmt.Sprintf("starts for secret %q", SecretForMountOptionsPrefix+nsc.Name))

	var oldSecret *corev1.Secret
	for _, s := range secretList.Items {
		if s.Name == SecretForMountOptionsPrefix+nsc.Name {
			oldSecret = &s
			break
		}
	}

	if oldSecret == nil {
		err := fmt.Errorf("[reconcileSecretUpdateFunc] unable to find a secret %s for the NFSStorageClass, name: %s", SecretForMountOptionsPrefix+nsc.Name, nsc.Name)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileSecretUpdateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Debug(fmt.Sprintf("successfully found a secret %q for the NFSStorageClass, name: %q", oldSecret.Name, nsc.Name))

	newSecret := configureSecret(nsc, controllerNamespace)

	// Keys, not values: %+v on a Secret prints Data, which is what the share is
	// mounted with.
	log.Trace("comparing secrets", "name", newSecret.Name,
		"oldKeys", secretKeys(oldSecret.Data), "newKeys", secretKeys(newSecret.Data))

	err := cl.Update(ctx, newSecret)
	if err != nil {
		err = fmt.Errorf("[reconcileSecretUpdateFunc] unable to update a Secret %s: %w", newSecret.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileSecretUpdateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("ends the reconciliation for Secret %q", newSecret.Name))

	return false, nil
}

func reconcileSecretDeleteFunc(ctx context.Context, cl client.Client, apiReader client.Reader, recorder conditions.EventRecorder, log logger.Logger, secretList *corev1.SecretList, nsc *v1alpha1.NFSStorageClass) (bool, error) {
	log = log.Named("reconcileSecretDeleteFunc")

	log.Debug(fmt.Sprintf("tries to find a secret for the NFSStorageClass %q with name %q", nsc.Name, SecretForMountOptionsPrefix+nsc.Name))
	var secret *corev1.Secret
	for _, s := range secretList.Items {
		if s.Name == SecretForMountOptionsPrefix+nsc.Name {
			secret = &s
			break
		}
	}
	if secret == nil {
		log.Info(fmt.Sprintf("no secret found for the NFSStorageClass, name: %s", nsc.Name))
	}

	if secret != nil {
		log.Info(fmt.Sprintf("successfully found a secret for the NFSStorageClass %s", nsc.Name))

		if err := checkSecretUsage(ctx, apiReader, secret.Namespace, secret.Name); err != nil {
			err = fmt.Errorf("[reconcileSecretDeleteFunc] unable to delete a secret %s: %w", secret.Name, err)
			conditionReason := conditions.ReasonReconcileFailed
			if inuse.IsInUse(err) {
				conditionReason = conditions.ReasonInUse
			}
			upErr := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, fmt.Sprintf("Unable to delete a secret, err: %s", err.Error()), conditionReason)
			if upErr != nil {
				upErr = fmt.Errorf("[reconcileSecretDeleteFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upErr)
				err = errors.Join(err, upErr)
			}
			return true, err
		}

		log.Debug(fmt.Sprintf("starts removing a finalizer %s from the Secret, name: %s", NFSStorageClassControllerFinalizerName, secret.Name))
		_, err := removeFinalizerIfExists(ctx, cl, secret, NFSStorageClassControllerFinalizerName)
		if err != nil {
			err = fmt.Errorf("[reconcileSecretDeleteFunc] unable to remove a finalizer %s from the Secret %s: %w", NFSStorageClassControllerFinalizerName, secret.Name, err)
			upErr := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, fmt.Sprintf("Unable to remove a finalizer, err: %s", err.Error()))
			if upErr != nil {
				upErr = fmt.Errorf("[reconcileSecretDeleteFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upErr)
				err = errors.Join(err, upErr)
			}
			return true, err
		}

		err = cl.Delete(ctx, secret)
		if err != nil {
			err = fmt.Errorf("[reconcileSecretDeleteFunc] unable to delete a secret %s: %w", secret.Name, err)
			upErr := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, fmt.Sprintf("Unable to delete a secret, err: %s", err.Error()))
			if upErr != nil {
				upErr = fmt.Errorf("[reconcileSecretDeleteFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upErr)
				err = errors.Join(err, upErr)
			}
			return true, err
		}
	}

	log.Info(fmt.Sprintf("ends the reconciliation for Secret %q", SecretForMountOptionsPrefix+nsc.Name))

	log.Debug(fmt.Sprintf("starts removing a finalizer %s from the NFSStorageClass, name: %s", NFSStorageClassControllerFinalizerName, nsc.Name))
	removed, err := removeFinalizerIfExists(ctx, cl, nsc, NFSStorageClassControllerFinalizerName)
	if err != nil {
		err = fmt.Errorf("[reconcileSecretDeleteFunc] unable to remove a finalizer %s from the NFSStorageClass %s: %w", NFSStorageClassControllerFinalizerName, nsc.Name, err)
		upErr := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, fmt.Sprintf("Unable to remove a finalizer, err: %s", err.Error()))
		if upErr != nil {
			upErr = fmt.Errorf("[reconcileSecretDeleteFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upErr)
			err = errors.Join(err, upErr)
		}
		return true, err
	}
	log.Debug(fmt.Sprintf("the NFSStorageClass %s finalizer %s was removed: %t", nsc.Name, NFSStorageClassControllerFinalizerName, removed))

	return false, nil
}

func IdentifyReconcileFuncForStorageClass(log logger.Logger, scList *storagev1.StorageClassList, nsc *v1alpha1.NFSStorageClass, controllerNamespace string, ignoredLabelPrefixes []string) (reconcileType string, oldSC, newSC *storagev1.StorageClass) {
	log = log.Named("IdentifyReconcileFuncForStorageClass")

	oldSC = findStorageClass(scList, nsc.Name)
	if oldSC == nil {
		log.Debug(fmt.Sprintf("no storage class found for the NFSStorageClass %s", nsc.Name))
	} else {
		log.Debug(fmt.Sprintf("finds old storage class for the NFSStorageClass %s", nsc.Name))
		log.Trace(fmt.Sprintf("old storage class: %+v", oldSC))
	}

	if shouldReconcileByDeleteFunc(nsc) {
		return DeleteReconcile, oldSC, nil
	}

	newSC = ConfigureStorageClass(oldSC, nsc, controllerNamespace, ignoredLabelPrefixes)
	log.Debug(fmt.Sprintf("successfully configurated new storage class for the NFSStorageClass %s", nsc.Name))
	log.Trace(fmt.Sprintf("new storage class: %+v", newSC))

	if shouldReconcileStorageClassByCreateFunc(oldSC, nsc) {
		return CreateReconcile, nil, newSC
	}

	updateType := shouldReconcileStorageClassByRecreateOrUpdateFunc(log, oldSC, newSC, nsc)

	if updateType != "" {
		return updateType, oldSC, newSC
	}

	return "", oldSC, newSC
}

func shouldReconcileStorageClassByCreateFunc(oldSC *storagev1.StorageClass, nsc *v1alpha1.NFSStorageClass) bool {
	if nsc.DeletionTimestamp != nil {
		return false
	}

	if oldSC != nil {
		return false
	}

	return true
}

func shouldReconcileStorageClassByRecreateOrUpdateFunc(log logger.Logger, oldSC, newSC *storagev1.StorageClass, nsc *v1alpha1.NFSStorageClass) string {
	log = log.Named("shouldReconcileStorageClassByUpdateFunc")

	if nsc.DeletionTimestamp != nil {
		return ""
	}

	if oldSC == nil {
		return ""
	}

	needRecreate, diff := CompareStorageClasses(oldSC, newSC)
	if diff != "" {
		if needRecreate {
			log.Debug(fmt.Sprintf("a storage class %s should be recreated. Diff: %s", oldSC.Name, diff))
			return RecreateReconcile
		}
		log.Debug(fmt.Sprintf("a storage class %s should be updated. Diff: %s", oldSC.Name, diff))
		return UpdateReconcile
	}

	return ""
}

func shouldReconcileByDeleteFunc(obj metav1.Object) bool {
	return obj.GetDeletionTimestamp() != nil
}

func findStorageClass(scList *storagev1.StorageClassList, name string) *storagev1.StorageClass {
	for _, sc := range scList.Items {
		if sc.Name == name {
			return &sc
		}
	}
	return nil
}

// nolint:unparam
func removeFinalizerIfExists(ctx context.Context, cl client.Client, obj metav1.Object, finalizerName string) (bool, error) {
	removed := false
	finalizers := obj.GetFinalizers()
	for i, f := range finalizers {
		if f == finalizerName {
			finalizers = append(finalizers[:i], finalizers[i+1:]...)
			removed = true
			break
		}
	}

	if removed {
		obj.SetFinalizers(finalizers)
		err := cl.Update(ctx, obj.(client.Object))
		if err != nil {
			return false, err
		}
	}

	return removed, nil
}

func CompareStorageClasses(sc, newSC *storagev1.StorageClass) (bool, string) {
	var diffs []string
	needRecreate := false

	if sc.ReclaimPolicy != nil && newSC.ReclaimPolicy != nil && *sc.ReclaimPolicy != *newSC.ReclaimPolicy {
		diffs = append(diffs, fmt.Sprintf("ReclaimPolicy: %s -> %s", *sc.ReclaimPolicy, *newSC.ReclaimPolicy))
		needRecreate = true
	}

	if sc.AllowVolumeExpansion != nil &&
		newSC.AllowVolumeExpansion != nil &&
		*sc.AllowVolumeExpansion != *newSC.AllowVolumeExpansion {
		diffs = append(diffs,
			fmt.Sprintf("AllowVolumeExpansion: %t -> %t", *sc.AllowVolumeExpansion, *newSC.AllowVolumeExpansion))
		needRecreate = true
	}

	if sc.VolumeBindingMode != nil && newSC.VolumeBindingMode != nil && *sc.VolumeBindingMode != *newSC.VolumeBindingMode {
		diffs = append(diffs,
			fmt.Sprintf("VolumeBindingMode: %s -> %s", *sc.VolumeBindingMode, *newSC.VolumeBindingMode))
		needRecreate = true
	}

	if !cmp.Equal(sc.Parameters, newSC.Parameters) {
		diffs = append(diffs,
			fmt.Sprintf("Parameters diff: %s", cmp.Diff(sc.Parameters, newSC.Parameters)))
		needRecreate = true
	}

	if !cmp.Equal(sc.MountOptions, newSC.MountOptions) {
		diffs = append(diffs,
			fmt.Sprintf("MountOptions diff: %s", cmp.Diff(sc.MountOptions, newSC.MountOptions)))
	}

	if !cmp.Equal(sc.Labels, newSC.Labels) {
		diffs = append(diffs,
			fmt.Sprintf("Labels diff: %s", cmp.Diff(sc.Labels, newSC.Labels)))
	}

	if !cmp.Equal(sc.Annotations, newSC.Annotations) {
		diffs = append(diffs,
			fmt.Sprintf("Annotations diff: %s", cmp.Diff(sc.Annotations, newSC.Annotations)))
	}

	return needRecreate, strings.Join(diffs, ", ")
}

func addFinalizerIfNotExists(ctx context.Context, cl client.Client, obj metav1.Object, finalizerName string) (bool, error) {
	added := false
	finalizers := obj.GetFinalizers()
	if !slices.Contains(finalizers, finalizerName) {
		finalizers = append(finalizers, finalizerName)
		added = true
	}

	if added {
		obj.SetFinalizers(finalizers)
		err := cl.Update(ctx, obj.(client.Object))
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

func ConfigureStorageClass(oldSC *storagev1.StorageClass, nsc *v1alpha1.NFSStorageClass, controllerNamespace string, ignoredLabelPrefixes []string) *storagev1.StorageClass {
	reclaimPolicy := corev1.PersistentVolumeReclaimPolicy(nsc.Spec.ReclaimPolicy)
	volumeBindingMode := storagev1.VolumeBindingMode(nsc.Spec.VolumeBindingMode)
	AllowVolumeExpansion := AllowVolumeExpansionDefaultValue

	newSc := &storagev1.StorageClass{
		TypeMeta: metav1.TypeMeta{
			Kind:       StorageClassKind,
			APIVersion: StorageClassAPIVersion,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      nsc.Name,
			Namespace: nsc.Namespace,
			Annotations: map[string]string{
				NFSStorageClassVolumeSnapshotClassAnnotationKey: nsc.Name,
			},
			Finalizers: []string{NFSStorageClassControllerFinalizerName},
		},
		Parameters:           GetSCParams(nsc, controllerNamespace),
		MountOptions:         GetSCMountOptions(nsc),
		Provisioner:          NFSStorageClassProvisioner,
		ReclaimPolicy:        &reclaimPolicy,
		VolumeBindingMode:    &volumeBindingMode,
		AllowVolumeExpansion: &AllowVolumeExpansion,
	}

	if oldSC != nil && oldSC.Annotations != nil {
		newSc.Annotations = labels.Merge(oldSC.Annotations, newSc.Annotations)
	}

	filteredLabels := filterLabelsForStorageClass(nsc.Labels, ignoredLabelPrefixes)
	if len(filteredLabels) > 0 {
		newSc.Labels = filteredLabels
		newSc.Labels[NFSStorageClassManagedLabelKey] = StorageClassManagedByValue
	} else {
		newSc.Labels = map[string]string{
			NFSStorageClassManagedLabelKey: StorageClassManagedByValue,
		}
	}

	return newSc
}

func filterLabelsForStorageClass(src map[string]string, ignoredPrefixes []string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		if isIgnoredLabelKey(k, ignoredPrefixes) {
			continue
		}
		out[k] = v
	}
	return out
}

// isIgnoredLabelKey reports whether key starts with any non-empty prefix from
// ignoredPrefixes. Empty prefixes are skipped explicitly: HasPrefix(_, "") is
// always true and would otherwise drop every label, breaking propagation.
func isIgnoredLabelKey(key string, ignoredPrefixes []string) bool {
	for _, p := range ignoredPrefixes {
		if p == "" {
			continue
		}
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// updateNFSStorageClassPhase records the outcome of a reconcile pass as the
// Ready condition, and derives status.phase and status.reason from it.
//
// The verdict comes in as a phase rather than as an error. This controller
// reports it from eighteen different call sites, and the phase vocabulary is
// exactly two values, so the two representations are in one-to-one
// correspondence: rewriting every call site to pass an error instead would be a
// large change with no observable difference in the result.
//
// Writing goes through conditions.UpdateStatus, which reads fresh state, skips
// the write when nothing changed, and retries on conflict — the three things the
// previous implementation's "TODO: add retry logic" stood for.
//
// A write that moves Ready records an Event on the NFSStorageClass through
// recorder, which may be nil.
func updateNFSStorageClassPhase(ctx context.Context, cl client.Client, recorder conditions.EventRecorder, nsc *v1alpha1.NFSStorageClass, phase, reason string, conditionReason ...string) error {
	// The generation that was actually reconciled. Taken from the object the
	// caller reconciled rather than from the one read inside UpdateStatus: if
	// the spec changed in between, observedGeneration must still point at the
	// generation this verdict is about.
	generation := nsc.Generation

	cond := metav1.Condition{
		Type:               v1alpha1.ConditionTypeReady,
		Status:             metav1.ConditionTrue,
		Reason:             conditions.ReasonReconciled,
		Message:            reason,
		ObservedGeneration: generation,
	}
	if phase != CreatedStatusPhase {
		cond.Status = metav1.ConditionFalse
		cond.Reason = conditions.ReasonReconcileFailed
	}
	if len(conditionReason) > 0 {
		cond.Reason = conditionReason[0]
	}
	if cond.Message == "" {
		// The success path passes no reason, and a condition with an empty
		// message tells `kubectl describe` nothing.
		cond.Message = fmt.Sprintf("the NFSStorageClass is in the %s phase", phase)
	}
	// The schema caps the message at 32768, and the failure paths pass
	// err.Error() straight through. Over the cap the API server rejects the
	// whole status write, so the resource keeps reporting its previous verdict
	// and the reconcile fails on the write rather than on what actually went
	// wrong. conditions.Set does not truncate: it is a thin wrapper over
	// meta.SetStatusCondition, and only the library's Ready and
	// ReadyWithMessage builders truncate for you.
	cond.Message = conditions.TruncateMessage(cond.Message)

	return conditions.UpdateStatus(ctx, cl, nsc, func(sc *v1alpha1.NFSStorageClass) {
		if sc.Status == nil {
			sc.Status = &v1alpha1.NFSStorageClassStatus{}
		}
		sc.Status.ObservedGeneration = generation
		conditions.Set(&sc.Status.Conditions, cond)
		sc.Status.Phase = phaseFromReady(sc.Status.Conditions)
		sc.Status.Reason = cond.Message
	}, conditions.WithEvents(recorder, nfsStorageClassConditions))
}

// phaseFromReady maps the Ready condition onto the deprecated status.phase:
// Created for True, Failed for False, and nothing while Ready is Unknown or
// absent.
func phaseFromReady(conds []metav1.Condition) string {
	ready := conditions.Get(conds, v1alpha1.ConditionTypeReady)
	switch {
	case ready == nil:
		return ""
	case ready.Status == metav1.ConditionTrue:
		return CreatedStatusPhase
	case ready.Status == metav1.ConditionFalse:
		return FailedStatusPhase
	default:
		return ""
	}
}

// nfsStorageClassConditions is how conditions.WithEvents reads the conditions
// of an NFSStorageClass. It runs on the object as read from the API server,
// whose status may still be nil.
func nfsStorageClassConditions(sc *v1alpha1.NFSStorageClass) []metav1.Condition {
	if sc.Status == nil {
		return nil
	}
	return sc.Status.Conditions
}

func recreateStorageClass(ctx context.Context, cl client.Client, apiReader client.Reader, oldSC, newSC *storagev1.StorageClass) error {
	// It is necessary to pass the original StorageClass to the delete operation because
	// the deletion will not succeed if the fields in the StorageClass provided to delete
	// differ from those currently in the cluster.
	err := deleteStorageClass(ctx, cl, apiReader, oldSC)
	if err != nil {
		err = fmt.Errorf("[recreateStorageClass] unable to delete a storage class %s: %w", oldSC.Name, err)
		return err
	}

	err = cl.Create(ctx, newSC)
	if err != nil {
		err = fmt.Errorf("[recreateStorageClass] unable to create a storage class %s: %w", newSC.Name, err)
		return err
	}

	return nil
}

// deleteStorageClass removes sc only after an uncached, cluster-wide check
// finds no PersistentVolume and no unbound PersistentVolumeClaim still using
// it. An *inuse.Error leaves the StorageClass, including its finalizer,
// untouched; the caller retries later rather than stranding live volumes
// without the class that provisioned them.
func deleteStorageClass(ctx context.Context, cl client.Client, apiReader client.Reader, sc *storagev1.StorageClass) error {
	if !slices.Contains(allowedProvisioners, sc.Provisioner) {
		return fmt.Errorf("a storage class %s with provisioner %s does not belong to allowed provisioners: %v", sc.Name, sc.Provisioner, allowedProvisioners)
	}

	if err := checkStorageClassUsage(ctx, apiReader, sc.Name); err != nil {
		return err
	}

	_, err := removeFinalizerIfExists(ctx, cl, sc, NFSStorageClassControllerFinalizerName)
	if err != nil {
		return err
	}

	err = cl.Delete(ctx, sc)
	if err != nil {
		return err
	}

	return nil
}

// checkStorageClassUsage fails closed: a reader error or a nil/misconfigured
// apiReader blocks deletion the same way an *inuse.Error does, rather than
// risking a check that silently found nothing because it could not look.
func checkStorageClassUsage(ctx context.Context, apiReader client.Reader, name string) error {
	usage, err := inuse.StorageClassUsage(ctx, apiReader, name)
	if err != nil {
		return fmt.Errorf("checking StorageClass %s for PersistentVolumes and PersistentVolumeClaims still using it: %w", name, err)
	}
	if usage.InUse() {
		return &inuse.Error{Resource: "StorageClass " + name, Usage: usage}
	}
	return nil
}

// checkSecretUsage fails closed, like checkStorageClassUsage: a reader error
// or a nil/misconfigured apiReader blocks deletion of the mount-options
// Secret the same way an *inuse.Error does. The Secret is set as the
// StorageClass's provisioner- and snapshotter-secret, so external-provisioner
// and external-snapshotter copy its name and namespace onto the
// PersistentVolumes and VolumeSnapshotContents they create; deleting it while
// any of those still exist would leave a later DeleteVolume or
// DeleteSnapshot call without the credentials it needs.
func checkSecretUsage(ctx context.Context, apiReader client.Reader, namespace, name string) error {
	usage, err := inuse.SecretUsage(ctx, apiReader, types.NamespacedName{Namespace: namespace, Name: name}, allowedProvisioners)
	if err != nil {
		return fmt.Errorf("checking Secret %s/%s for PersistentVolumes and VolumeSnapshotContents still using it: %w", namespace, name, err)
	}
	if usage.InUse() {
		return &inuse.Error{Resource: "Secret " + namespace + "/" + name, Usage: usage}
	}
	return nil
}

func GetSCMountOptions(nsc *v1alpha1.NFSStorageClass) []string {
	mountOptions := []string{}

	if nsc.Spec.Connection.NFSVersion != "" {
		mountOptions = append(mountOptions, "nfsvers="+nsc.Spec.Connection.NFSVersion)
	}

	if commonfeature.TLSEnabled() {
		if nsc.Spec.Connection.Mtls {
			mountOptions = append(mountOptions, "xprtsec=mtls")
		} else if nsc.Spec.Connection.Tls {
			mountOptions = append(mountOptions, "xprtsec=tls")
		}
	}

	if nsc.Spec.MountOptions != nil {
		if nsc.Spec.MountOptions.MountMode != "" {
			mountOptions = append(mountOptions, nsc.Spec.MountOptions.MountMode)
		}

		if nsc.Spec.MountOptions.Timeout > 0 {
			mountOptions = append(mountOptions, "timeo="+strconv.Itoa(nsc.Spec.MountOptions.Timeout))
		}

		if nsc.Spec.MountOptions.Retransmissions > 0 {
			mountOptions = append(mountOptions, "retrans="+strconv.Itoa(nsc.Spec.MountOptions.Retransmissions))
		}

		if nsc.Spec.MountOptions.ReadOnly != nil {
			if *nsc.Spec.MountOptions.ReadOnly {
				mountOptions = append(mountOptions, "ro")
			} else {
				mountOptions = append(mountOptions, "rw")
			}
		}

		if nsc.Spec.MountOptions.NoSuid {
			mountOptions = append(mountOptions, "nosuid")
		}

		if nsc.Spec.MountOptions.NoDev {
			mountOptions = append(mountOptions, "nodev")
		}
	}

	return mountOptions
}

func GetSCParams(nsc *v1alpha1.NFSStorageClass, controllerNamespace string) map[string]string {
	params := make(map[string]string)

	params[serverParamKey] = nsc.Spec.Connection.Host
	params[shareParamKey] = nsc.Spec.Connection.Share
	params[ProvisionerSecretNameKey] = SecretForMountOptionsPrefix + nsc.Name
	params[ProvisionerSecretNamespaceKey] = controllerNamespace

	if nsc.Spec.ChmodPermissions != "" {
		params[MountPermissionsParamKey] = nsc.Spec.ChmodPermissions
	}

	if nsc.Spec.Connection.SubDir != "" {
		params[SubDirParamKey] = nsc.Spec.Connection.SubDir
	}

	return params
}

func IdentifyReconcileFuncForSecret(log logger.Logger, secretList *corev1.SecretList, nsc *v1alpha1.NFSStorageClass, controllerNamespace string) (reconcileType string, err error) {
	if shouldReconcileByDeleteFunc(nsc) {
		return DeleteReconcile, nil
	}

	if shouldReconcileSecretByCreateFunc(secretList, nsc) {
		return CreateReconcile, nil
	}

	should, err := shouldReconcileSecretByUpdateFunc(log, secretList, nsc, controllerNamespace)
	if err != nil {
		return "", err
	}
	if should {
		return UpdateReconcile, nil
	}

	return "", nil
}

func shouldReconcileSecretByCreateFunc(secretList *corev1.SecretList, nsc *v1alpha1.NFSStorageClass) bool {
	if nsc.DeletionTimestamp != nil {
		return false
	}

	for _, s := range secretList.Items {
		if s.Name == SecretForMountOptionsPrefix+nsc.Name {
			return false
		}
	}

	return true
}

func shouldReconcileSecretByUpdateFunc(log logger.Logger, secretList *corev1.SecretList, nsc *v1alpha1.NFSStorageClass, controllerNamespace string) (bool, error) {
	log = log.Named("shouldReconcileSecretByUpdateFunc")

	if nsc.DeletionTimestamp != nil {
		return false, nil
	}

	secretSelector := labels.Set(map[string]string{
		NFSStorageClassManagedLabelKey: NFSStorageClassManagedLabelValue,
	})

	for _, oldSecret := range secretList.Items {
		if oldSecret.Name == SecretForMountOptionsPrefix+nsc.Name {
			newSecret := configureSecret(nsc, controllerNamespace)
			if !secretDataMatches(oldSecret.Data, newSecret.StringData) {
				log.Debug(fmt.Sprintf("a secret %s should be updated", oldSecret.Name))
				if !labels.Set(oldSecret.Labels).AsSelector().Matches(secretSelector) {
					err := fmt.Errorf("a secret %q does not have a label %s=%s", oldSecret.Name, NFSStorageClassManagedLabelKey, NFSStorageClassManagedLabelValue)
					return false, err
				}
				return true, nil
			}

			if !labels.Set(oldSecret.Labels).AsSelector().Matches(secretSelector) {
				log.Debug(fmt.Sprintf("a secret %s should be updated. The label %s=%s is missing", oldSecret.Name, NFSStorageClassManagedLabelKey, NFSStorageClassManagedLabelValue))
				return true, nil
			}

			return false, nil
		}
	}

	log.Debug(fmt.Sprintf("a secret %s not found. It should be created", SecretForMountOptionsPrefix+nsc.Name))
	log.Trace(fmt.Sprintf("secret list: %+v", secretList))
	return true, nil
}

// secretDataMatches reports whether a Secret's stored Data already holds what
// stringData would write. The API server folds StringData into Data at write
// time and never returns StringData on a read, so comparing a freshly read
// Secret's StringData (always empty) against a newly built one's StringData
// found a difference on every single pass and rewrote the Secret whether or
// not its actual content had changed.
func secretDataMatches(data map[string][]byte, stringData map[string]string) bool {
	if len(data) != len(stringData) {
		return false
	}
	for k, v := range stringData {
		if !bytes.Equal(data[k], []byte(v)) {
			return false
		}
	}
	return true
}

func configureSecret(nsc *v1alpha1.NFSStorageClass, controllerNamespace string) *corev1.Secret {
	mountOptions := GetSCMountOptions(nsc)
	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Secret",
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretForMountOptionsPrefix + nsc.Name,
			Namespace: controllerNamespace,
			Labels: map[string]string{
				NFSStorageClassManagedLabelKey: NFSStorageClassManagedLabelValue,
			},
			Finalizers: []string{NFSStorageClassControllerFinalizerName},
		},
		StringData: map[string]string{
			MountOptionsSecretKey: strings.Join(mountOptions, ","),
		},
	}

	if nsc.Spec.VolumeCleanup != "" {
		secret.StringData[volumeCleanupMethodKey] = nsc.Spec.VolumeCleanup
	}

	return secret
}

// VolumeSnaphotClass
func IdentifyReconcileFuncForVSClass(log logger.Logger, vsClassList *snapshotv1.VolumeSnapshotClassList, nsc *v1alpha1.NFSStorageClass, controllerNamespace string) (reconcileType string, oldVSClass, newVSClass *snapshotv1.VolumeSnapshotClass) {
	log = log.Named("IdentifyReconcileFuncForVSClass")

	oldVSClass = findVSClass(vsClassList, nsc.Name)

	if oldVSClass == nil {
		log.Debug(fmt.Sprintf("no volume snapshot class found for the NFSStorageClass %s", nsc.Name))
	} else {
		log.Debug(fmt.Sprintf("finds old volume snapshot class for the NFSStorageClass %s", nsc.Name))
		log.Trace(fmt.Sprintf("old volume snapshot class: %+v", oldVSClass))
	}

	if shouldReconcileByDeleteFunc(nsc) {
		return DeleteReconcile, oldVSClass, nil
	}

	newVSClass = ConfigureVSClass(oldVSClass, nsc, controllerNamespace)
	log.Debug(fmt.Sprintf("successfully configurated new volume snapshot class for the NFSStorageClass %s", nsc.Name))
	log.Trace(fmt.Sprintf("new volume snapshot class: %+v", newVSClass))

	if shouldReconcileVSClassByCreateFunc(oldVSClass, nsc) {
		return CreateReconcile, nil, newVSClass
	}

	if shouldReconcileVSClassByUpdateFunc(log, oldVSClass, newVSClass, nsc) {
		return UpdateReconcile, oldVSClass, newVSClass
	}

	return "", oldVSClass, newVSClass
}

func shouldReconcileVSClassByCreateFunc(oldVSClass *snapshotv1.VolumeSnapshotClass, nsc *v1alpha1.NFSStorageClass) bool {
	if nsc.DeletionTimestamp != nil {
		return false
	}

	if oldVSClass != nil {
		return false
	}

	return true
}

func shouldReconcileVSClassByUpdateFunc(log logger.Logger, oldVSClass, newVSClass *snapshotv1.VolumeSnapshotClass, nsc *v1alpha1.NFSStorageClass) bool {
	if nsc.DeletionTimestamp != nil {
		return false
	}

	if oldVSClass == nil {
		return false
	}

	diff := CompareVSClasses(oldVSClass, newVSClass)
	if diff != "" {
		log.Named("shouldReconcileVSClassByUpdateFunc").Debug(fmt.Sprintf("a volume snapshot class %s should be updated. Diff: %s", oldVSClass.Name, diff))
		return true
	}

	return false
}

func findVSClass(vsClassList *snapshotv1.VolumeSnapshotClassList, name string) *snapshotv1.VolumeSnapshotClass {
	for _, vsClass := range vsClassList.Items {
		if vsClass.Name == name {
			return &vsClass
		}
	}
	return nil
}

func ConfigureVSClass(oldVSClass *snapshotv1.VolumeSnapshotClass, nsc *v1alpha1.NFSStorageClass, controllerNamespace string) *snapshotv1.VolumeSnapshotClass {
	deletionPolicy := snapshotv1.DeletionPolicy(nsc.Spec.ReclaimPolicy)

	newVSClass := &snapshotv1.VolumeSnapshotClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:      nsc.Name,
			Namespace: nsc.Namespace,
			Labels: map[string]string{
				NFSStorageClassManagedLabelKey: NFSStorageClassManagedLabelValue,
			},
			Finalizers: []string{NFSStorageClassControllerFinalizerName},
		},
		Driver:         NFSStorageClassProvisioner,
		DeletionPolicy: deletionPolicy,
		Parameters: map[string]string{
			MountOptionsParamKey:          strings.Join(GetSCMountOptions(nsc), ","),
			MountPermissionsParamKey:      nsc.Spec.ChmodPermissions,
			SnapshotterSecretNameKey:      SecretForMountOptionsPrefix + nsc.Name,
			SnapshotterSecretNamespaceKey: controllerNamespace,
		},
	}

	if oldVSClass != nil {
		if oldVSClass.Labels != nil {
			newVSClass.Labels = labels.Merge(oldVSClass.Labels, newVSClass.Labels)
		}
		if oldVSClass.Annotations != nil {
			newVSClass.Annotations = oldVSClass.Annotations
		}
	}

	return newVSClass
}

func CompareVSClasses(vsClass, newVSClass *snapshotv1.VolumeSnapshotClass) string {
	var diffs []string

	if vsClass.DeletionPolicy != newVSClass.DeletionPolicy {
		diffs = append(diffs, fmt.Sprintf("DeletionPolicy: %s -> %s", vsClass.DeletionPolicy, newVSClass.DeletionPolicy))
	}

	if !cmp.Equal(vsClass.Parameters, newVSClass.Parameters) {
		diffs = append(diffs,
			fmt.Sprintf("Parameters diff: %s", cmp.Diff(vsClass.Parameters, newVSClass.Parameters)))
	}

	if !cmp.Equal(vsClass.Labels, newVSClass.Labels) {
		diffs = append(diffs,
			fmt.Sprintf("Labels diff: %s", cmp.Diff(vsClass.Labels, newVSClass.Labels)))
	}

	if !cmp.Equal(vsClass.Annotations, newVSClass.Annotations) {
		diffs = append(diffs,
			fmt.Sprintf("Annotations diff: %s", cmp.Diff(vsClass.Annotations, newVSClass.Annotations)))
	}

	return strings.Join(diffs, ", ")
}

func reconcileVolumeSnapshotClassCreateFunc(
	ctx context.Context,
	cl client.Client,
	recorder conditions.EventRecorder,
	log logger.Logger,
	newVSClass *snapshotv1.VolumeSnapshotClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileVolumeSnapshotClassCreateFunc")

	log.Debug(fmt.Sprintf("starts for VolumeSnapshotClass %q", newVSClass.Name))
	log.Trace(fmt.Sprintf("volume snapshot class: %+v", newVSClass))

	err := cl.Create(ctx, newVSClass)
	if err != nil {
		err = fmt.Errorf("[reconcileVolumeSnapshotClassCreateFunc] unable to create a VolumeSnapshotClass %s: %w", newVSClass.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileVolumeSnapshotClassCreateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("successfully create volume snapshot class, name: %s", newVSClass.Name))

	return false, nil
}

func reconcileVolumeSnapshotClassUpdateFunc(
	ctx context.Context,
	cl client.Client,
	recorder conditions.EventRecorder,
	log logger.Logger,
	oldVSClass *snapshotv1.VolumeSnapshotClass,
	newVSClass *snapshotv1.VolumeSnapshotClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileVolumeSnapshotClassUpdateFunc")

	log.Debug(fmt.Sprintf("starts for VolumeSnapshotClass %q", newVSClass.Name))

	newVSClass.ResourceVersion = oldVSClass.ResourceVersion
	err := cl.Update(ctx, newVSClass)
	if err != nil {
		err = fmt.Errorf("[reconcileVolumeSnapshotClassUpdateFunc] unable to update a VolumeSnapshotClass %s: %w", newVSClass.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileVolumeSnapshotClassUpdateFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("successfully updated a VolumeSnapshotClass, name: %s", newVSClass.Name))

	return false, nil
}

func reconcileVolumeSnapshotClassDeleteFunc(
	ctx context.Context,
	cl client.Client,
	recorder conditions.EventRecorder,
	log logger.Logger,
	oldVSClass *snapshotv1.VolumeSnapshotClass,
	nsc *v1alpha1.NFSStorageClass,
) (bool, error) {
	log = log.Named("reconcileVolumeSnapshotClassDeleteFunc")

	log.Debug(fmt.Sprintf("starts for VolumeSnapshotClass %q", nsc.Name))

	if oldVSClass == nil {
		log.Info(fmt.Sprintf("no volume snapshot class found for the NFSStorageClass, name: %s", nsc.Name))
		log.Debug("ends the reconciliation")
		return false, nil
	}

	log.Info(fmt.Sprintf("successfully found a volume snapshot class %s for the NFSStorageClass %s", oldVSClass.Name, nsc.Name))
	log.Trace(fmt.Sprintf("volume snapshot class: %+v", oldVSClass))

	if !slices.Contains(allowedProvisioners, oldVSClass.Driver) {
		log.Info(fmt.Sprintf("the volume snapshot class %s driver %s does not belong to allowed provisioners: %v. Skip deletion", oldVSClass.Name, oldVSClass.Driver, allowedProvisioners))
		return false, nil
	}

	err := deleteVolumeSnapshotClass(ctx, cl, oldVSClass)
	if err != nil {
		err = fmt.Errorf("[reconcileVolumeSnapshotClassDeleteFunc] unable to delete a volume snapshot class %s: %w", oldVSClass.Name, err)
		upError := updateNFSStorageClassPhase(ctx, cl, recorder, nsc, FailedStatusPhase, err.Error())
		if upError != nil {
			upError = fmt.Errorf("[reconcileVolumeSnapshotClassDeleteFunc] unable to update the NFSStorageClass %s: %w", nsc.Name, upError)
			err = errors.Join(err, upError)
		}
		return true, err
	}

	log.Info(fmt.Sprintf("successfully deleted a volume snapshot class, name: %s", oldVSClass.Name))

	log.Debug("ends the reconciliation")
	return false, nil
}

func deleteVolumeSnapshotClass(ctx context.Context, cl client.Client, vsClass *snapshotv1.VolumeSnapshotClass) error {
	if !slices.Contains(allowedProvisioners, vsClass.Driver) {
		return fmt.Errorf("a volume snapshot class %s with driver %s does not belong to allowed provisioners: %v", vsClass.Name, vsClass.Driver, allowedProvisioners)
	}

	_, err := removeFinalizerIfExists(ctx, cl, vsClass, NFSStorageClassControllerFinalizerName)
	if err != nil {
		return err
	}

	err = cl.Delete(ctx, vsClass)
	if err != nil {
		return err
	}

	return nil
}

// secretKeys returns the sorted key names of a Secret's data, so a Trace line can
// say what a Secret carries without printing what it carries.
func secretKeys(data map[string][]byte) []string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	return keys
}
