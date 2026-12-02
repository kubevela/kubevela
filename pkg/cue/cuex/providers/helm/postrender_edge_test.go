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

package helm

import (
	"bytes"
	"context"
	"math"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const edgeDeployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: ns
spec:
  replicas: 1
`

var _ = Describe("post-render edge cases", func() {
	It("forces an upgrade when the settings cannot be fingerprinted", func() {
		Expect(postRenderFingerprint(&PostRenderParams{Kustomize: &KustomizeParams{
			Images: []interface{}{math.Inf(1)},
		}})).To(Equal("unfingerprintable"))
	})

	It("reports a strategic-merge patch that cannot be marshaled", func() {
		r := &kustomizePostRenderer{params: &KustomizeParams{PatchesStrategicMerge: []interface{}{math.Inf(1)}}}
		_, err := r.Run(bytes.NewBufferString(edgeDeployment))
		Expect(err).To(MatchError(ContainSubstring("marshal patchesStrategicMerge[0]")))
	})

	It("reports settings that cannot be written to kustomization.yaml", func() {
		r := &kustomizePostRenderer{params: &KustomizeParams{Patches: []interface{}{math.Inf(1)}}}
		_, err := r.Run(bytes.NewBufferString(edgeDeployment))
		Expect(err).To(MatchError(ContainSubstring("marshal kustomization.yaml")))
	})

	It("skips empty documents in the CUE renderer", func() {
		r := &cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: `patch: metadata: labels: a: "1"`}}
		out, err := r.Run(bytes.NewBufferString("---\n---\n" + edgeDeployment))
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring(`a: "1"`))
	})

	It("reports a template that conflicts with the resource it is given", func() {
		r := &cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: `context: resource: kind: "Service"
patch: metadata: labels: a: "1"`}}
		_, err := r.Run(bytes.NewBufferString(edgeDeployment))
		Expect(err).To(MatchError(ContainSubstring("invalid template for Deployment")))
	})

	It("reports a patch that does not evaluate", func() {
		r := &cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: `patch: metadata: labels: a: "1" & "2"`}}
		_, err := r.Run(bytes.NewBufferString(edgeDeployment))
		Expect(err).To(HaveOccurred())
	})

	It("does not count a computed label as a patch field", func() {
		Expect(templateCanPatch(`("pa" + "tch"): metadata: labels: a: "1"`)).To(BeFalse())
	})
})
