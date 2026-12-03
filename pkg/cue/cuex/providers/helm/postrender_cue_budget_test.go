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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CUE post-render budget", func() {
	// slowTemplate takes about 3s, far longer than the shortened limit below, and then finishes.
	const slowTemplate = `import "list"
_n: len([for i in list.Range(0, 50000, 1) if i > 0 {i}])
patch: metadata: labels: n: "\(_n)"`
	const fastTemplate = `patch: metadata: labels: fast: "yes"`

	render := func(template string) (string, error) {
		out, err := (&cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: template}}).Run(bytes.NewBufferString(edgeDeployment))
		if err != nil {
			return "", err
		}
		return out.String(), nil
	}

	BeforeEach(func() {
		origTimeout, origSlots := cueEvalTimeout, cueEvalSlots
		DeferCleanup(func() { cueEvalTimeout, cueEvalSlots = origTimeout, origSlots })
		cueEvalTimeout = 100 * time.Millisecond
	})

	It("stops waiting for a template that runs past the limit", func() {
		start := time.Now()
		_, err := render(slowTemplate)
		Expect(err).To(MatchError(ContainSubstring("did not finish within 100ms")))
		Expect(time.Since(start)).To(BeNumerically("<", time.Second))
	})

	It("lets no more templates run than there are slots, and frees a slot when one finishes", func() {
		cueEvalSlots = make(chan struct{}, 1)
		_, err := render(slowTemplate)
		Expect(err).To(MatchError(ContainSubstring("did not finish within")))

		By("The slow template still holds the only slot")
		_, err = render(fastTemplate)
		Expect(err).To(MatchError(ContainSubstring("no CUE post-render slot was free")))

		By("Once it finishes, templates run again")
		cueEvalTimeout = 30 * time.Second
		Eventually(func() (string, error) { return render(fastTemplate) }, 60*time.Second, 200*time.Millisecond).
			Should(ContainSubstring(`fast: "yes"`))
	})

	It("reports a template that panics instead of crashing", func() {
		r := &cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: fastTemplate}}
		_, err := r.evaluateWithin(context.Background(), bytes.NewBufferString(edgeDeployment), func(context.Context, *bytes.Buffer) (*bytes.Buffer, error) {
			panic("boom")
		})
		Expect(err).To(MatchError(ContainSubstring("cue post-renderer: evaluation panicked: boom")))
	})

	It("still runs a normal template", func() {
		out, err := render(fastTemplate)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring(`fast: "yes"`))
	})
})
