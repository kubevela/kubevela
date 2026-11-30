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

package addon

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = Describe("system.apis against an API server", func() {
	It("finds a served kind at any version, and not one that is missing", func() {
		cli, err := client.New(cfg, client.Options{})
		Expect(err).NotTo(HaveOccurred())
		got, err := discoverAPIs(cli.RESTMapper(), map[string]APIRef{
			"vela":   {Group: "core.oam.dev", Kind: "Application"},
			"argocd": {Group: "argoproj.io", Kind: "Application"},
			"pods":   {Kind: "Pod"},
		}, map[string]bool{})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(map[string]bool{"vela": true, "argocd": false, "pods": true}))
	})
})
