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
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("kustomize patch entries", func() {
	var (
		server *httptest.Server
		hits   atomic.Int32
	)
	BeforeEach(func() {
		hits.Store(0)
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = w.Write([]byte("- op: add\n  path: /metadata/labels\n  value: {fetched: \"yes\"}\n"))
		}))
		DeferCleanup(server.Close)
	})

	run := func(params *KustomizeParams) error {
		_, err := (&kustomizePostRenderer{params: params}).Run(bytes.NewBufferString(edgeDeployment))
		return err
	}
	target := map[string]interface{}{"kind": "Deployment"}

	It("refuses a patch read from a path, and fetches nothing", func() {
		err := run(&KustomizeParams{Patches: []interface{}{
			map[string]interface{}{"patch": "", "path": server.URL, "target": target},
		}})
		Expect(err).To(MatchError(ContainSubstring(`patches[0]: "path" is not allowed`)))
		Expect(hits.Load()).To(BeZero(), "no request is sent")
	})

	It("refuses a JSON 6902 patch read from a path, and fetches nothing", func() {
		err := run(&KustomizeParams{PatchesJson6902: []interface{}{
			map[string]interface{}{"path": server.URL, "target": target},
		}})
		Expect(err).To(MatchError(ContainSubstring(`patchesJson6902[0]: "path" is not allowed`)))
		Expect(hits.Load()).To(BeZero(), "no request is sent")
	})

	It("refuses an entry that is not a patch object", func() {
		Expect(run(&KustomizeParams{Patches: []interface{}{"some-file.yaml"}})).
			To(MatchError(ContainSubstring("patches[0]: must be an object")))
	})

	It("refuses an entry without an inline patch", func() {
		Expect(run(&KustomizeParams{Patches: []interface{}{map[string]interface{}{"target": target}}})).
			To(MatchError(ContainSubstring(`patches[0]: "patch" must be a non-empty string`)))
	})

	It("still applies an inline patch with a target and options", func() {
		out, err := (&kustomizePostRenderer{params: &KustomizeParams{Patches: []interface{}{
			map[string]interface{}{
				"patch":   "- op: add\n  path: /metadata/labels\n  value: {tier: blue}\n",
				"target":  target,
				"options": map[string]interface{}{"allowNameChange": false},
			},
		}}}).Run(bytes.NewBufferString(edgeDeployment))
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("tier: blue"))
	})
})
