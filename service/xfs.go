/*
 Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.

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

package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dell/csi-unity/k8sutils"
	"github.com/dell/csi-unity/service/logging"
	"github.com/dell/gofsutil"
	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"
)

const (
	unityPVNameKey       = "csi.storage.k8s.io/pv/name"
	unityPVCNameKey      = "csi.storage.k8s.io/pvc/name"
	unityPVCNamespaceKey = "csi.storage.k8s.io/pvc/namespace"

	unityPVCLookupTimeout = 5 * time.Second
)

// formatAndMountWithResult is a variable so unit tests can inject gofsutil XFS results and errors.
var formatAndMountWithResult = gofsutil.FormatAndMountWithResult

// unityXFSEventRecorder posts XFS warning events on PVCs. The PVC client is
// used to resolve the PVC UID so the event is associated with the object.
type unityXFSEventRecorder struct {
	recorder record.EventRecorder
	pvcs     typedcorev1.PersistentVolumeClaimsGetter
}

func validateUnityXFSFormatVersion(version string) error {
	switch version {
	case "", gofsutil.XFSFormatVersionV4, gofsutil.XFSFormatVersionV5:
		return nil
	default:
		return fmt.Errorf(
			"invalid xfsFormatVersion %q: valid values are %q, %q, or empty",
			version,
			gofsutil.XFSFormatVersionV4,
			gofsutil.XFSFormatVersionV5,
		)
	}
}

func addUnityXFSFormatVersion(resp *csi.CreateVolumeResponse, params map[string]string) {
	if resp == nil || resp.Volume == nil || params == nil {
		return
	}
	if resp.Volume.VolumeContext == nil {
		resp.Volume.VolumeContext = make(map[string]string)
	}
	for _, key := range []string{keyXFSFormatVersion, unityPVNameKey, unityPVCNameKey, unityPVCNamespaceKey} {
		if value := params[key]; value != "" {
			resp.Volume.VolumeContext[key] = value
		}
	}
}

func mapUnityXFSFormatError(err error, volumeID, fs string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, gofsutil.ErrXFSv4Unsupported):
		return status.Errorf(
			codes.FailedPrecondition,
			"XFS V4 unsupported for volume %s: this node is V5-only; remove xfsFormatVersion:v4 or migrate the volume",
			volumeID,
		)
	case errors.Is(err, gofsutil.ErrXFSCapabilityUnknown):
		return status.Errorf(
			codes.FailedPrecondition,
			"XFS V4 support could not be determined for volume %s: %v; no V4 volume was staged; remove xfsFormatVersion:v4 or fix node capability detection",
			volumeID,
			err,
		)
	case errors.Is(err, gofsutil.ErrXFSv4FormatOptionRejected):
		return status.Errorf(
			codes.InvalidArgument,
			"XFS V4 format options rejected for volume %s: use xfsFormatVersion:v4 instead: %v",
			volumeID,
			err,
		)
	case fs == "xfs":
		return status.Errorf(codes.Internal, "XFS format failed for volume %s: %v", volumeID, err)
	default:
		return status.Errorf(codes.Internal, "%s format/mount failed for volume %s: %v", fs, volumeID, err)
	}
}

func validateUnityExistingXFS(
	ctx context.Context,
	devicePath, filesystem, volumeID string,
	eventRecorder *unityXFSEventRecorder,
	volumeContext map[string]string,
) error {
	if filesystem != "xfs" {
		return nil
	}

	version, err := gofsutil.GetXFSFormatVersion(ctx, devicePath)
	if err != nil {
		return status.Errorf(codes.Internal, "could not determine XFS format for volume %s: %v", volumeID, err)
	}
	if version != gofsutil.XFSFormatVersionV4 {
		return nil
	}

	capability, err := gofsutil.DetectNodeXFSCapability(ctx)
	if err == nil && capability != nil && capability.SupportsV4 {
		return nil
	}
	if err == nil {
		err = gofsutil.ErrXFSv4Unsupported
	}

	var message string
	if errors.Is(err, gofsutil.ErrXFSCapabilityUnknown) {
		message = fmt.Sprintf(
			"XFS V4 support could not be determined for volume %s: %v; no fsck or mount was attempted; remove xfsFormatVersion:v4 or fix node capability detection",
			volumeID,
			err,
		)
	} else {
		message = fmt.Sprintf(
			"XFS V4 unsupported: volume %s uses V4, this node cannot safely mount it; remove xfsFormatVersion:v4 or migrate the volume",
			volumeID,
		)
	}
	emitUnityXFSWarning(ctx, eventRecorder, volumeContext, "XFSv4Unsupported", message)
	return status.Error(codes.FailedPrecondition, message)
}

func emitUnityXFSWarning(
	ctx context.Context,
	eventRecorder *unityXFSEventRecorder,
	volumeContext map[string]string,
	reason, message string,
) {
	log := logging.GetRunidLogger(ctx)
	if log == nil {
		log = logging.GetLogger().WithContext(ctx)
	}
	log.Warn(message)
	if eventRecorder == nil || eventRecorder.recorder == nil {
		log.Info("Event recorder unavailable; retaining XFS warning in the driver log")
		return
	}
	pvcName := volumeContext[unityPVCNameKey]
	namespace := volumeContext[unityPVCNamespaceKey]
	if pvcName == "" || namespace == "" {
		log.Info("PVC reference unavailable; retaining XFS warning in the driver log")
		return
	}
	ref := &corev1.ObjectReference{
		APIVersion: "v1",
		Kind:       "PersistentVolumeClaim",
		Name:       pvcName,
		Namespace:  namespace,
	}
	if eventRecorder.pvcs != nil {
		lookupCtx, cancel := context.WithTimeout(ctx, unityPVCLookupTimeout)
		defer cancel()
		pvc, err := eventRecorder.pvcs.PersistentVolumeClaims(namespace).Get(lookupCtx, pvcName, metav1.GetOptions{})
		if err != nil {
			log.Warnf("Failed to fetch PVC %s/%s for XFS event UID: %v", namespace, pvcName, err)
		} else {
			ref.UID = pvc.UID
			ref.ResourceVersion = pvc.ResourceVersion
		}
	}
	eventRecorder.recorder.Event(ref, corev1.EventTypeWarning, reason, message)
}

func newUnityXFSNodeEventRecorder(kubeConfigPath string) (*unityXFSEventRecorder, error) {
	clientset, err := k8sutils.CreateKubeClientSet(kubeConfigPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client for XFS events: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("failed to add scheme for XFS events: %w", err)
	}
	// The recorder is created once in BeforeServe and lives for the whole node
	// process; Unity has no service teardown hook, so the broadcaster goroutine
	// is intentionally left running until the process exits.
	broadcaster := record.NewBroadcaster()
	broadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: clientset.CoreV1().Events("")})
	return &unityXFSEventRecorder{
		recorder: broadcaster.NewRecorder(scheme, corev1.EventSource{Component: "csi-unity-node"}),
		pvcs:     clientset.CoreV1(),
	}, nil
}
