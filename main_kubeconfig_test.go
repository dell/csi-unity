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
package main

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/dell/gocsi"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestMainAcceptsKubeconfigFlag(t *testing.T) {
	if os.Getenv("CSM_MAIN_KUBECONFIG_HELPER") == "1" {
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
		os.Args = []string{
			"csi-unity",
			"--driver-config=config.yaml",
			"--driver-name=csi-unity.dellemc.com",
			"--driver-secret=secret.yaml",
			"--kubeconfig=/tmp/kubeconfig",
		}

		mainR(
			func(context.Context, string, string, string, gocsi.StoragePluginProvider) {},
			func(string) (kubernetes.Interface, error) {
				return fake.NewSimpleClientset(), nil
			},
			func(kubernetes.Interface, string, string, time.Duration, time.Duration, time.Duration, func(context.Context)) {
			},
		)
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("could not locate test executable: %v", err)
	}

	cmd := exec.Command(executable, "-test.run=TestMainAcceptsKubeconfigFlag") // #nosec G204 -- executable is the current test binary.
	cmd.Env = append(os.Environ(), "CSM_MAIN_KUBECONFIG_HELPER=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("main rejected --kubeconfig: %v\n%s", err, output)
	}
}
