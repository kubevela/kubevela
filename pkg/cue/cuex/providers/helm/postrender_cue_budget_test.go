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
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CUE post-render budget", func() {
	// slowTemplate takes about 3s for each resource, far longer than the shortened
	// limit below, and then finishes. It reads context.resource, so CUE does the work
	// for each resource rather than once when the template is built.
	const slowTemplate = `import "list"
_n: len([for i in list.Range(0, 50000+len(context.resource.metadata.name), 1) if i > 0 {i}])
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
		Expect(err).To(MatchError(ContainSubstring("did not finish within 100ms for Deployment web")))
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
		_, err := bounded(r, "a resource", func() (*bytes.Buffer, error) {
			panic("boom")
		})
		Expect(err).To(MatchError(ContainSubstring("cue post-renderer: evaluation panicked: boom")))
	})

	It("gives each resource its own limit, so a large chart is not cut short", func() {
		tmpl := `import "list"
_n: len([for i in list.Range(0, 20000+len(context.resource.metadata.name), 1) if i > 0 {i}])
patch: metadata: labels: n: "\(_n)"`
		run := func(manifests *bytes.Buffer) (string, error) {
			out, err := (&cuePostRenderer{ctx: context.Background(), params: &CUEParams{Template: tmpl}}).Run(manifests)
			if err != nil {
				return "", err
			}
			return out.String(), nil
		}

		By("Timing one resource, so the limit fits this machine")
		cueEvalTimeout = time.Minute
		start := time.Now()
		_, err := run(bytes.NewBufferString(edgeDeployment))
		Expect(err).NotTo(HaveOccurred())
		one := time.Since(start)

		By("Each resource takes a third of the limit, and six of them take twice as long as it")
		cueEvalTimeout = 3 * one
		var manifests bytes.Buffer
		for i := 0; i < 6; i++ {
			manifests.WriteString("---\n" + strings.Replace(edgeDeployment, "name: web", fmt.Sprintf("name: web-%d", i), 1))
		}
		start = time.Now()
		out, err := run(&manifests)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(out, `"n": "20004"`)).To(Equal(6))
		Expect(time.Since(start)).To(BeNumerically(">", cueEvalTimeout), "the release took longer than one limit")
	})

	It("bounds work the template does when it is built", func() {
		// Nothing here reads context, so CUE does the work once, when it builds the template.
		_, err := render(`import "list"
_n: len([for i in list.Range(0, 50000, 1) if i > 0 {i}])
patch: metadata: labels: n: "\(_n)"`)
		Expect(err).To(MatchError(ContainSubstring("did not finish within 100ms for the template")))
	})

	It("still runs a normal template", func() {
		out, err := render(fastTemplate)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring(`fast: "yes"`))
	})
})
