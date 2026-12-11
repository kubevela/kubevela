/*
Copyright 2026 The KubeVela Authors.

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

package app

import (
	"bytes"
	"os/exec"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// vela-cluster-core holds no cloud logic: the cloud SDKs live in the credential providers.
var _ = It("vela-cluster-core imports no cloud SDK", func() {
	var stderr bytes.Buffer
	cmd := exec.Command("go", "list", "-deps", "github.com/oam-dev/kubevela/cmd/cluster-core")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	Expect(err).NotTo(HaveOccurred(), "go list: %s", stderr.String())
	deps := strings.Fields(string(out))
	Expect(deps).To(ContainElement("github.com/oam-dev/kubevela/pkg/spokecluster/credential"))
	for _, dep := range deps {
		for _, cloud := range []string{"github.com/aws/", "cloud.google.com/", "github.com/Azure/"} {
			Expect(dep).NotTo(HavePrefix(cloud))
		}
	}
})
