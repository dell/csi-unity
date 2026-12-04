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
	"os"
	"path/filepath"
	"testing"

	"github.com/dell/csi-unity/service/logging"
	"github.com/dell/gofsutil"
	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

type capturedXFSEvent struct {
	ref       *corev1.ObjectReference
	eventType string
	reason    string
	message   string
}

type captureXFSRecorder struct {
	events []capturedXFSEvent
}

func unityXFSTestContext() context.Context {
	return context.WithValue(context.Background(), logging.UnityLogger, logrus.NewEntry(logrus.New()))
}

func (r *captureXFSRecorder) Event(object runtime.Object, eventType, reason, message string) {
	r.events = append(r.events, capturedXFSEvent{object.(*corev1.ObjectReference), eventType, reason, message})
}

func (r *captureXFSRecorder) Eventf(object runtime.Object, eventType, reason, messageFmt string, _ ...interface{}) {
	r.Event(object, eventType, reason, messageFmt)
}

func (r *captureXFSRecorder) AnnotatedEventf(object runtime.Object, _ map[string]string, eventType, reason, messageFmt string, _ ...interface{}) {
	r.Event(object, eventType, reason, messageFmt)
}

func TestEmitUnityXFSWarning(t *testing.T) {
	pvcContext := map[string]string{unityPVCNameKey: "pvc-1", unityPVCNamespaceKey: "ns-1"}
	existingPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "pvc-1", Namespace: "ns-1", UID: "pvc-uid-1", ResourceVersion: "42"},
	}

	t.Run("sets PVC UID so the event is associated with the PVC", func(t *testing.T) {
		rec := &captureXFSRecorder{}
		er := &unityXFSEventRecorder{recorder: rec, pvcs: fake.NewSimpleClientset(existingPVC).CoreV1()}
		emitUnityXFSWarning(unityXFSTestContext(), er, pvcContext, "XFSv4Deprecated", "msg")
		assert.Len(t, rec.events, 1)
		ev := rec.events[0]
		assert.Equal(t, corev1.EventTypeWarning, ev.eventType)
		assert.Equal(t, "XFSv4Deprecated", ev.reason)
		assert.Equal(t, "msg", ev.message)
		assert.Equal(t, "PersistentVolumeClaim", ev.ref.Kind)
		assert.Equal(t, "pvc-1", ev.ref.Name)
		assert.Equal(t, "ns-1", ev.ref.Namespace)
		assert.EqualValues(t, "pvc-uid-1", ev.ref.UID)
		assert.Equal(t, "42", ev.ref.ResourceVersion)
	})

	t.Run("still emits the event when the PVC lookup fails", func(t *testing.T) {
		rec := &captureXFSRecorder{}
		er := &unityXFSEventRecorder{recorder: rec, pvcs: fake.NewSimpleClientset().CoreV1()}
		emitUnityXFSWarning(unityXFSTestContext(), er, pvcContext, "XFSv4Unsupported", "msg")
		assert.Len(t, rec.events, 1)
		assert.Equal(t, "pvc-1", rec.events[0].ref.Name)
		assert.Empty(t, rec.events[0].ref.UID)
	})

	t.Run("emits without UID when no PVC client is configured", func(t *testing.T) {
		rec := &captureXFSRecorder{}
		emitUnityXFSWarning(unityXFSTestContext(), &unityXFSEventRecorder{recorder: rec}, pvcContext, "XFSv4Deprecated", "msg")
		assert.Len(t, rec.events, 1)
		assert.Empty(t, rec.events[0].ref.UID)
	})

	for name, volumeContext := range map[string]map[string]string{
		"missing PVC name":      {unityPVCNamespaceKey: "ns-1"},
		"missing PVC namespace": {unityPVCNameKey: "pvc-1"},
		"nil volume context":    nil,
	} {
		t.Run("logs only when "+name, func(t *testing.T) {
			rec := &captureXFSRecorder{}
			er := &unityXFSEventRecorder{recorder: rec, pvcs: fake.NewSimpleClientset(existingPVC).CoreV1()}
			emitUnityXFSWarning(unityXFSTestContext(), er, volumeContext, "XFSv4Deprecated", "msg")
			assert.Empty(t, rec.events)
		})
	}

	t.Run("falls back to the driver logger when the context has no Unity logger", func(t *testing.T) {
		rec := &captureXFSRecorder{}
		assert.NotPanics(t, func() {
			emitUnityXFSWarning(context.Background(), &unityXFSEventRecorder{recorder: rec}, pvcContext, "XFSv4Deprecated", "msg")
		})
		assert.Len(t, rec.events, 1)
	})

	t.Run("logs only when no recorder is configured", func(t *testing.T) {
		assert.NotPanics(t, func() {
			emitUnityXFSWarning(unityXFSTestContext(), nil, pvcContext, "XFSv4Deprecated", "msg")
			emitUnityXFSWarning(unityXFSTestContext(), &unityXFSEventRecorder{}, pvcContext, "XFSv4Deprecated", "msg")
		})
	})
}

func TestAddUnityXFSFormatVersion(t *testing.T) {
	params := map[string]string{
		keyXFSFormatVersion:   gofsutil.XFSFormatVersionV4,
		unityPVNameKey:        "pv-1",
		unityPVCNameKey:       "pvc-1",
		unityPVCNamespaceKey:  "ns-1",
		"ignored-empty-value": "",
	}
	response := &csi.CreateVolumeResponse{Volume: &csi.Volume{}}

	addUnityXFSFormatVersion(response, params)

	assert.Equal(t, gofsutil.XFSFormatVersionV4, response.Volume.VolumeContext[keyXFSFormatVersion])
	assert.Equal(t, "pv-1", response.Volume.VolumeContext[unityPVNameKey])
	assert.Equal(t, "pvc-1", response.Volume.VolumeContext[unityPVCNameKey])
	assert.Equal(t, "ns-1", response.Volume.VolumeContext[unityPVCNamespaceKey])
	assert.NotContains(t, response.Volume.VolumeContext, "ignored-empty-value")

	response.Volume.VolumeContext["existing"] = "value"
	addUnityXFSFormatVersion(response, map[string]string{keyXFSFormatVersion: gofsutil.XFSFormatVersionV5})
	assert.Equal(t, gofsutil.XFSFormatVersionV5, response.Volume.VolumeContext[keyXFSFormatVersion])
	assert.Equal(t, "value", response.Volume.VolumeContext["existing"])

	addUnityXFSFormatVersion(nil, params)
	addUnityXFSFormatVersion(&csi.CreateVolumeResponse{}, params)
	addUnityXFSFormatVersion(response, nil)
}

func TestValidateUnityXFSFormatVersion(t *testing.T) {
	for _, value := range []string{"", gofsutil.XFSFormatVersionV4, gofsutil.XFSFormatVersionV5} {
		assert.NoError(t, validateUnityXFSFormatVersion(value))
	}
	for _, value := range []string{"V4", "V5", "v3"} {
		err := validateUnityXFSFormatVersion(value)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), gofsutil.XFSFormatVersionV4)
		assert.Contains(t, err.Error(), gofsutil.XFSFormatVersionV5)
	}
}

func TestMapUnityXFSFormatError(t *testing.T) {
	assert.NoError(t, mapUnityXFSFormatError(nil, "volume-1", "xfs"))

	tests := []struct {
		name    string
		err     error
		fs      string
		code    codes.Code
		message string
	}{
		{name: "unsupported", err: gofsutil.ErrXFSv4Unsupported, fs: "xfs", code: codes.FailedPrecondition, message: "XFS V4"},
		{name: "unknown", err: gofsutil.ErrXFSCapabilityUnknown, fs: "xfs", code: codes.FailedPrecondition, message: "XFS V4"},
		{name: "raw option", err: gofsutil.ErrXFSv4FormatOptionRejected, fs: "xfs", code: codes.InvalidArgument, message: "XFS V4"},
		{name: "generic xfs", err: errors.New("format failed"), fs: "xfs", code: codes.Internal, message: "XFS format failed"},
		{name: "generic ext4", err: errors.New("mount failed"), fs: "ext4", code: codes.Internal, message: "ext4 format/mount failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mapUnityXFSFormatError(tt.err, "volume-1", tt.fs)
			assert.Equal(t, tt.code, status.Code(err))
			assert.Contains(t, err.Error(), tt.message)
			assert.Contains(t, err.Error(), "volume-1")
			if tt.fs != "xfs" {
				assert.NotContains(t, err.Error(), "XFS")
			}
		})
	}
}

func TestNewUnityXFSNodeEventRecorderRejectsInvalidKubeconfig(t *testing.T) {
	_, err := newUnityXFSNodeEventRecorder("/path/that/does/not/exist")
	assert.Error(t, err)
}

func TestNewUnityXFSNodeEventRecorderCreatesRecorder(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "kubeconfig")
	config := `apiVersion: v1
clusters:
- cluster:
    server: https://127.0.0.1
  name: test
contexts:
- context:
    cluster: test
    user: test
  name: test
current-context: test
kind: Config
users:
- name: test
  user: {}
`
	assert.NoError(t, os.WriteFile(configPath, []byte(config), 0o600))

	recorder, err := newUnityXFSNodeEventRecorder(configPath)
	assert.NoError(t, err)
	assert.NotNil(t, recorder)
	assert.NotNil(t, recorder.recorder)
	assert.NotNil(t, recorder.pvcs)
}

func TestValidateUnityExistingXFSIgnoresNonXFS(t *testing.T) {
	assert.NoError(t, validateUnityExistingXFS(
		context.Background(),
		"/dev/unused",
		"ext4",
		"volume-1",
		nil,
		nil,
	))
}

func TestValidateUnityExistingXFSReportsFormatDetectionError(t *testing.T) {
	gofsutil.UseMockFS()
	previous := gofsutil.GOFSMock.InduceGetXFSFormatVersionError
	gofsutil.GOFSMock.InduceGetXFSFormatVersionError = true
	t.Cleanup(func() {
		gofsutil.GOFSMock.InduceGetXFSFormatVersionError = previous
	})

	err := validateUnityExistingXFS(
		context.Background(),
		"/dev/does-not-exist",
		"xfs",
		"volume-1",
		nil,
		nil,
	)
	assert.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "could not determine XFS format")
}

func TestValidateUnityExistingXFSFormatVersions(t *testing.T) {
	gofsutil.UseMockFS()
	previousVersion := gofsutil.GOFSMockXFSFormatVersion
	previousCapability := gofsutil.GOFSMockXFSCapability
	previousCapabilityError := gofsutil.GOFSMock.InduceDetectXFSCapabilityError
	t.Cleanup(func() {
		gofsutil.GOFSMockXFSFormatVersion = previousVersion
		gofsutil.GOFSMockXFSCapability = previousCapability
		gofsutil.GOFSMock.InduceDetectXFSCapabilityError = previousCapabilityError
	})
	pvcContext := map[string]string{unityPVCNameKey: "pvc-1", unityPVCNamespaceKey: "ns-1"}

	tests := []struct {
		name            string
		version         string
		capability      *gofsutil.XFSCapability
		capabilityError bool
		wantCode        codes.Code
		wantMessage     string
	}{
		{name: "V5 volume is accepted", version: gofsutil.XFSFormatVersionV5, wantCode: codes.OK},
		{
			name:       "V4 volume on V4-capable node is accepted",
			version:    gofsutil.XFSFormatVersionV4,
			capability: &gofsutil.XFSCapability{SupportsV4: true, SupportsV5: true},
			wantCode:   codes.OK,
		},
		{
			name:        "V4 volume on V5-only node is rejected",
			version:     gofsutil.XFSFormatVersionV4,
			capability:  &gofsutil.XFSCapability{SupportsV4: false, SupportsV5: true},
			wantCode:    codes.FailedPrecondition,
			wantMessage: "XFS V4 unsupported",
		},
		{
			name:            "V4 volume with unknown node capability is rejected",
			version:         gofsutil.XFSFormatVersionV4,
			capabilityError: true,
			wantCode:        codes.FailedPrecondition,
			wantMessage:     "could not be determined",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gofsutil.GOFSMockXFSFormatVersion = tt.version
			gofsutil.GOFSMockXFSCapability = tt.capability
			gofsutil.GOFSMock.InduceDetectXFSCapabilityError = tt.capabilityError
			rec := &captureXFSRecorder{}

			err := validateUnityExistingXFS(
				unityXFSTestContext(),
				"/dev/unused",
				"xfs",
				"volume-1",
				&unityXFSEventRecorder{recorder: rec},
				pvcContext,
			)

			assert.Equal(t, tt.wantCode, status.Code(err))
			if tt.wantCode == codes.OK {
				assert.NoError(t, err)
				assert.Empty(t, rec.events)
				return
			}
			assert.Contains(t, err.Error(), tt.wantMessage)
			assert.Contains(t, err.Error(), "volume-1")
			assert.Len(t, rec.events, 1)
			assert.Equal(t, "XFSv4Unsupported", rec.events[0].reason)
			assert.Equal(t, corev1.EventTypeWarning, rec.events[0].eventType)
		})
	}
}

// resetUnityXFSMocks enables the gofsutil mock and restores every XFS-related
// mock knob, the mount table and the format/mount hook after the test.
func resetUnityXFSMocks(t *testing.T) {
	t.Helper()
	gofsutil.UseMockFS()
	previousMounts := gofsutil.GOFSMockMounts
	previousVersion := gofsutil.GOFSMockXFSFormatVersion
	previousCapability := gofsutil.GOFSMockXFSCapability
	previousResult := gofsutil.GOFSMockXFSFormatResult
	previousMock := gofsutil.GOFSMock
	previousFormatAndMount := formatAndMountWithResult
	t.Cleanup(func() {
		gofsutil.GOFSMockMounts = previousMounts
		gofsutil.GOFSMockXFSFormatVersion = previousVersion
		gofsutil.GOFSMockXFSCapability = previousCapability
		gofsutil.GOFSMockXFSFormatResult = previousResult
		gofsutil.GOFSMock = previousMock
		formatAndMountWithResult = previousFormatAndMount
	})
	gofsutil.GOFSMockMounts = nil
}

// countFormatAndMount wraps formatAndMountWithResult and returns a pointer to
// the number of times staging reached the format/mount step.
func countFormatAndMount(t *testing.T) *int {
	t.Helper()
	calls := 0
	next := formatAndMountWithResult
	formatAndMountWithResult = func(ctx context.Context, source, target, fsType string, options ...string) (*gofsutil.XFSFormatResult, error) {
		calls++
		return next(ctx, source, target, fsType, options...)
	}
	return &calls
}

func TestHandleStageMountXFS(t *testing.T) {
	device := &Device{FullPath: "/dev/xfs-test", Name: "xfs-test", RealDev: "/dev/xfs-test"}
	pvcContext := map[string]string{unityPVCNameKey: "pvc-1", unityPVCNamespaceKey: "ns-1"}
	v4Token := gofsutil.XFSFormatVersionPrefix + gofsutil.XFSFormatVersionV4

	t.Run("default request formats without a version token or warning", func(t *testing.T) {
		resetUnityXFSMocks(t)
		rec := &captureXFSRecorder{}
		err := handleStageMount(unityXFSTestContext(), []string{"nouuid"}, device, "xfs", t.TempDir(), "", "volume-1",
			pvcContext, &unityXFSEventRecorder{recorder: rec})
		assert.NoError(t, err)
		assert.Len(t, gofsutil.GOFSMockMounts, 1)
		assert.Equal(t, []string{"nouuid"}, gofsutil.GOFSMockMounts[0].Opts)
		assert.Empty(t, rec.events)
	})

	t.Run("v4 request forwards the version token without mutating caller flags", func(t *testing.T) {
		resetUnityXFSMocks(t)
		flags := make([]string, 1, 4)
		flags[0] = "nouuid"
		err := handleStageMount(unityXFSTestContext(), flags, device, "xfs", t.TempDir(), gofsutil.XFSFormatVersionV4,
			"volume-1", pvcContext, nil)
		assert.NoError(t, err)
		assert.Len(t, gofsutil.GOFSMockMounts, 1)
		assert.Equal(t, []string{"nouuid", v4Token}, gofsutil.GOFSMockMounts[0].Opts)
		assert.Equal(t, []string{"nouuid"}, flags)
		assert.Empty(t, flags[:2][1], "caller backing array must not receive the version token")
	})

	t.Run("v4 creation emits one XFSv4Deprecated warning", func(t *testing.T) {
		resetUnityXFSMocks(t)
		gofsutil.GOFSMockXFSFormatResult = &gofsutil.XFSFormatResult{
			Version: gofsutil.XFSFormatVersionV4,
			Warning: gofsutil.ErrXFSv4Deprecated,
		}
		rec := &captureXFSRecorder{}
		err := handleStageMount(unityXFSTestContext(), nil, device, "xfs", t.TempDir(), gofsutil.XFSFormatVersionV4,
			"volume-1", pvcContext, &unityXFSEventRecorder{recorder: rec})
		assert.NoError(t, err)
		assert.Len(t, rec.events, 1)
		assert.Equal(t, "XFSv4Deprecated", rec.events[0].reason)
		assert.Equal(t, corev1.EventTypeWarning, rec.events[0].eventType)
		assert.Contains(t, rec.events[0].message, "volume-1")
		assert.Contains(t, rec.events[0].message, "xfsFormatVersion:v4")
	})

	tests := []struct {
		name      string
		err       error
		wantCode  codes.Code
		wantEvent bool
	}{
		{name: "V5-only node refuses V4", err: gofsutil.ErrXFSv4Unsupported, wantCode: codes.FailedPrecondition, wantEvent: true},
		{name: "unknown capability refuses V4", err: gofsutil.ErrXFSCapabilityUnknown, wantCode: codes.FailedPrecondition, wantEvent: true},
		{name: "raw V4 options are rejected", err: gofsutil.ErrXFSv4FormatOptionRejected, wantCode: codes.InvalidArgument},
		{name: "generic failure is internal", err: errors.New("mkfs failed"), wantCode: codes.Internal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetUnityXFSMocks(t)
			formatAndMountWithResult = func(context.Context, string, string, string, ...string) (*gofsutil.XFSFormatResult, error) {
				return nil, tt.err
			}
			rec := &captureXFSRecorder{}
			err := handleStageMount(unityXFSTestContext(), nil, device, "xfs", t.TempDir(), gofsutil.XFSFormatVersionV4,
				"volume-1", pvcContext, &unityXFSEventRecorder{recorder: rec})
			assert.Equal(t, tt.wantCode, status.Code(err))
			assert.Contains(t, err.Error(), "volume-1")
			if !tt.wantEvent {
				assert.Empty(t, rec.events)
				return
			}
			assert.Len(t, rec.events, 1)
			assert.Equal(t, "XFSv4Unsupported", rec.events[0].reason)
			assert.Equal(t, status.Convert(err).Message(), rec.events[0].message)
		})
	}
}

func TestStageVolumeXFS(t *testing.T) {
	devicePath := filepath.Join(t.TempDir(), "device")
	assert.NoError(t, os.WriteFile(devicePath, nil, 0o600))
	previousBlockCheck := isBlockDeviceToBeValidatedForTest
	isBlockDeviceToBeValidatedForTest = true
	t.Cleanup(func() { isBlockDeviceToBeValidatedForTest = previousBlockCheck })

	newRequest := func(xfsFormatVersion string) *csi.NodeStageVolumeRequest {
		volumeContext := map[string]string{unityPVCNameKey: "pvc-1", unityPVCNamespaceKey: "ns-1"}
		if xfsFormatVersion != "" {
			volumeContext[keyXFSFormatVersion] = xfsFormatVersion
		}
		return &csi.NodeStageVolumeRequest{
			VolumeId:      "volume-1",
			VolumeContext: volumeContext,
			VolumeCapability: &csi.VolumeCapability{
				AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{FsType: "xfs"}},
				AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
			},
		}
	}

	t.Run("existing V4 volume on V5-only node is refused before format or mount", func(t *testing.T) {
		resetUnityXFSMocks(t)
		gofsutil.GOFSMock.InduceGetDiskFormatType = "xfs"
		gofsutil.GOFSMockXFSFormatVersion = gofsutil.XFSFormatVersionV4
		gofsutil.GOFSMockXFSCapability = &gofsutil.XFSCapability{SupportsV4: false, SupportsV5: true}
		calls := countFormatAndMount(t)
		rec := &captureXFSRecorder{}

		err := stageVolume(unityXFSTestContext(), newRequest(""), filepath.Join(t.TempDir(), "staging"), devicePath,
			&unityXFSEventRecorder{recorder: rec})

		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, err.Error(), "XFS V4 unsupported")
		assert.Zero(t, *calls)
		assert.Empty(t, gofsutil.GOFSMockMounts)
		assert.Len(t, rec.events, 1)
		assert.Equal(t, "XFSv4Unsupported", rec.events[0].reason)
	})

	t.Run("existing V4 volume with unknown node capability is refused before format or mount", func(t *testing.T) {
		resetUnityXFSMocks(t)
		gofsutil.GOFSMock.InduceGetDiskFormatType = "xfs"
		gofsutil.GOFSMockXFSFormatVersion = gofsutil.XFSFormatVersionV4
		gofsutil.GOFSMock.InduceDetectXFSCapabilityError = true
		calls := countFormatAndMount(t)

		err := stageVolume(unityXFSTestContext(), newRequest(""), filepath.Join(t.TempDir(), "staging"), devicePath, nil)

		assert.Equal(t, codes.FailedPrecondition, status.Code(err))
		assert.Contains(t, err.Error(), "could not be determined")
		assert.Zero(t, *calls)
	})

	t.Run("existing V4 volume on V4-capable node is staged", func(t *testing.T) {
		resetUnityXFSMocks(t)
		gofsutil.GOFSMock.InduceGetDiskFormatType = "xfs"
		gofsutil.GOFSMockXFSFormatVersion = gofsutil.XFSFormatVersionV4
		gofsutil.GOFSMockXFSCapability = &gofsutil.XFSCapability{SupportsV4: true, SupportsV5: true}
		calls := countFormatAndMount(t)

		err := stageVolume(unityXFSTestContext(), newRequest(""), filepath.Join(t.TempDir(), "staging"), devicePath, nil)

		assert.NoError(t, err)
		assert.Equal(t, 1, *calls)
	})

	t.Run("existing V5 volume is staged without a capability probe", func(t *testing.T) {
		resetUnityXFSMocks(t)
		gofsutil.GOFSMock.InduceGetDiskFormatType = "xfs"
		gofsutil.GOFSMockXFSFormatVersion = gofsutil.XFSFormatVersionV5
		gofsutil.GOFSMock.InduceDetectXFSCapabilityError = true
		rec := &captureXFSRecorder{}

		err := stageVolume(unityXFSTestContext(), newRequest(""), filepath.Join(t.TempDir(), "staging"), devicePath,
			&unityXFSEventRecorder{recorder: rec})

		assert.NoError(t, err)
		assert.Empty(t, rec.events)
	})

	for _, version := range []string{"", gofsutil.XFSFormatVersionV5} {
		t.Run("fresh device with xfsFormatVersion="+version+" formats without a capability probe", func(t *testing.T) {
			resetUnityXFSMocks(t)
			gofsutil.GOFSMock.InduceDetectXFSCapabilityError = true
			rec := &captureXFSRecorder{}

			err := stageVolume(unityXFSTestContext(), newRequest(version), filepath.Join(t.TempDir(), "staging"), devicePath,
				&unityXFSEventRecorder{recorder: rec})

			assert.NoError(t, err)
			assert.Len(t, gofsutil.GOFSMockMounts, 1)
			assert.Contains(t, gofsutil.GOFSMockMounts[0].Opts, "nouuid")
			if version == "" {
				assert.NotContains(t, gofsutil.GOFSMockMounts[0].Opts, gofsutil.XFSFormatVersionPrefix+gofsutil.XFSFormatVersionV4)
				assert.NotContains(t, gofsutil.GOFSMockMounts[0].Opts, gofsutil.XFSFormatVersionPrefix+gofsutil.XFSFormatVersionV5)
			} else {
				assert.Contains(t, gofsutil.GOFSMockMounts[0].Opts, gofsutil.XFSFormatVersionPrefix+version)
			}
			assert.Empty(t, rec.events)
		})
	}

	t.Run("fresh device with xfsFormatVersion=v4 forwards the version to format", func(t *testing.T) {
		resetUnityXFSMocks(t)

		err := stageVolume(unityXFSTestContext(), newRequest(gofsutil.XFSFormatVersionV4), filepath.Join(t.TempDir(), "staging"),
			devicePath, nil)

		assert.NoError(t, err)
		assert.Len(t, gofsutil.GOFSMockMounts, 1)
		assert.Contains(t, gofsutil.GOFSMockMounts[0].Opts, gofsutil.XFSFormatVersionPrefix+gofsutil.XFSFormatVersionV4)
	})

	t.Run("disk format inspection failure stops staging before format or mount", func(t *testing.T) {
		resetUnityXFSMocks(t)
		gofsutil.GOFSMock.InduceGetDiskFormatError = true
		calls := countFormatAndMount(t)

		err := stageVolume(unityXFSTestContext(), newRequest(""), filepath.Join(t.TempDir(), "staging"), devicePath, nil)

		assert.Equal(t, codes.Internal, status.Code(err))
		assert.Contains(t, err.Error(), "could not determine existing disk format")
		assert.Zero(t, *calls)
	})
}
