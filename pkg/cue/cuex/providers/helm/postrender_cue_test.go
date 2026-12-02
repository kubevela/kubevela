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
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// decodeManifests parses a rendered manifest bundle into objects keyed by
// "<kind>/<name>" so assertions can address a single resource.
func decodeManifests(buf *bytes.Buffer) map[string]*unstructured.Unstructured {
	objs := map[string]*unstructured.Unstructured{}
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(buf.Bytes()), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err != nil {
			if err == io.EOF {
				break
			}
			Fail(fmt.Sprintf("failed to decode: %v", err))
		}
		if len(obj.Object) == 0 {
			continue
		}
		objs[fmt.Sprintf("%s/%s", obj.GetKind(), obj.GetName())] = obj
	}
	return objs
}

const twoResourceManifest = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  replicas: 1
  template:
    spec:
      containers:
      - name: app
        image: nginx:1.0
        env:
        - name: EXISTING
          value: "keep"
---
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  ports:
  - port: 80
`

func newCUERenderer(template string) *cuePostRenderer {
	return &cuePostRenderer{
		ctx:    context.Background(),
		params: &CUEParams{Template: template},
		velaCtx: &ContextParams{
			AppName:      "my-app",
			AppNamespace: "my-app-ns",
			Name:         "my-component",
			Namespace:    "test-ns",
		},
	}
}

var _ = Describe("cuePostRenderer", func() {

	It("should patch a scalar field on every resource", func() {
		renderer := newCUERenderer(`
patch: metadata: labels: tier: "backend"
`)
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		objs := decodeManifests(result)
		Expect(objs).To(HaveLen(2))
		Expect(objs["Deployment/web"].GetLabels()).To(HaveKeyWithValue("tier", "backend"))
		Expect(objs["Service/web"].GetLabels()).To(HaveKeyWithValue("tier", "backend"))
	})

	It("should leave resources the template does not target untouched", func() {
		renderer := newCUERenderer(`
patch: {
	if context.resource.kind == "Deployment" {
		spec: {
			// +patchStrategy=retainKeys
			replicas: 5
		}
	}
}
`)
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		objs := decodeManifests(result)
		replicas, found, err := unstructured.NestedInt64(objs["Deployment/web"].Object, "spec", "replicas")
		Expect(err).ShouldNot(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(replicas).To(Equal(int64(5)))

		// The Service must be byte-for-byte semantically unchanged: no patch
		// field is produced for it, so it passes through the decode/encode
		// round-trip only.
		Expect(objs["Service/web"].Object).To(HaveKey("spec"))
		Expect(objs["Service/web"].Object).ToNot(HaveKey("status"))
		ports, found, err := unstructured.NestedSlice(objs["Service/web"].Object, "spec", "ports")
		Expect(err).ShouldNot(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(ports).To(HaveLen(1))
	})

	It("should merge into a list by patchKey instead of replacing it", func() {
		renderer := newCUERenderer(`
patch: {
	if context.resource.kind == "Deployment" {
		spec: template: spec: {
			// +patchKey=name
			containers: [{
				name: "app"
				// +patchKey=name
				env: [{name: "ENV", value: "prod"}]
			}]
		}
	}
}
`)
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		objs := decodeManifests(result)
		containers, found, err := unstructured.NestedSlice(objs["Deployment/web"].Object, "spec", "template", "spec", "containers")
		Expect(err).ShouldNot(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(containers).To(HaveLen(1))

		container := containers[0].(map[string]interface{})
		// The untouched fields of the matched container survive the merge.
		Expect(container["image"]).To(Equal("nginx:1.0"))

		env := container["env"].([]interface{})
		Expect(env).To(HaveLen(2))
		Expect(env[0]).To(Equal(map[string]interface{}{"name": "EXISTING", "value": "keep"}))
		Expect(env[1]).To(Equal(map[string]interface{}{"name": "ENV", "value": "prod"}))
	})

	It("should replace a list when patchStrategy=replace is set", func() {
		renderer := newCUERenderer(`
patch: {
	if context.resource.kind == "Deployment" {
		spec: template: spec: {
			// +patchStrategy=replace
			containers: [{name: "only", image: "busybox"}]
		}
	}
}
`)
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		objs := decodeManifests(result)
		containers, _, err := unstructured.NestedSlice(objs["Deployment/web"].Object, "spec", "template", "spec", "containers")
		Expect(err).ShouldNot(HaveOccurred())
		Expect(containers).To(HaveLen(1))
		Expect(containers[0].(map[string]interface{})["name"]).To(Equal("only"))
	})

	It("should expose the KubeVela context alongside the resource", func() {
		renderer := newCUERenderer(`
patch: metadata: annotations: {
	"example.com/app":       context.appName
	"example.com/namespace": context.appNamespace
	"example.com/component": context.name
	"example.com/self":      context.resource.metadata.name
}
`)
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		annotations := decodeManifests(result)["Deployment/web"].GetAnnotations()
		Expect(annotations["example.com/app"]).To(Equal("my-app"))
		Expect(annotations["example.com/namespace"]).To(Equal("my-app-ns"))
		Expect(annotations["example.com/component"]).To(Equal("my-component"))
		Expect(annotations["example.com/self"]).To(Equal("web"))
	})

	It("should tolerate a missing vela context", func() {
		renderer := &cuePostRenderer{
			ctx:    context.Background(),
			params: &CUEParams{Template: `patch: metadata: labels: tier: "backend"`},
		}
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())
		Expect(decodeManifests(result)["Deployment/web"].GetLabels()).To(HaveKeyWithValue("tier", "backend"))
	})

	It("should pass manifests through when the template produces no patch field", func() {
		renderer := newCUERenderer(`somethingElse: {foo: "bar"}`)
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())
		Expect(decodeManifests(result)).To(HaveLen(2))
	})

	It("should pass manifests through unchanged for nil, empty, or blank templates", func() {
		for _, params := range []*CUEParams{nil, {Template: ""}, {Template: "   \n\t "}} {
			renderer := &cuePostRenderer{ctx: context.Background(), params: params}
			in := bytes.NewBufferString(twoResourceManifest)
			result, err := renderer.Run(in)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(result).To(BeIdenticalTo(in), "expected the input buffer to be returned untouched")
		}
	})

	It("should pass through an empty manifest bundle", func() {
		renderer := newCUERenderer(`patch: metadata: labels: tier: "backend"`)
		in := &bytes.Buffer{}
		result, err := renderer.Run(in)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(result).To(BeIdenticalTo(in))
	})

	It("should fail on a template that does not parse", func() {
		renderer := newCUERenderer(`patch: {this is not cue`)
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cue post-renderer"))
	})

	It("should fail on a patch that conflicts with the rendered resource", func() {
		renderer := newCUERenderer(`
patch: {
	if context.resource.kind == "Deployment" {
		spec: replicas: "not-an-int"
	}
}
`)
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Deployment"))
	})

	It("should reject overriding a concrete value without retainKeys", func() {
		// Unification cannot narrow an already-concrete scalar, so overriding a
		// value the chart rendered requires an explicit +patchStrategy=retainKeys.
		// Failing loudly here is what keeps a silent no-op from shipping.
		renderer := newCUERenderer(`
patch: {
	if context.resource.kind == "Deployment" {
		spec: replicas: 5
	}
}
`)
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("conflicting values"))
	})

	It("should fail on a patch that leaves the resource incomplete", func() {
		renderer := newCUERenderer(`patch: metadata: labels: tier: string`)
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("incomplete"))
	})

	It("should fail on malformed input manifests", func() {
		renderer := newCUERenderer(`patch: metadata: labels: tier: "backend"`)
		_, err := renderer.Run(bytes.NewBufferString("this: is: not: valid: yaml:\n\t- broken"))
		Expect(err).To(HaveOccurred())
	})

	It("should stop when the context is cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		renderer := &cuePostRenderer{
			ctx:    ctx,
			params: &CUEParams{Template: `patch: metadata: labels: tier: "backend"`},
		}
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cancelled"))
	})

	It("should not compile the template when already cancelled", func() {
		// The template below does not parse. If cancellation is detected before
		// compilation, as it should be, the error names the cancellation; if the
		// compile ran first it would report the syntax error instead.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		renderer := &cuePostRenderer{
			ctx:    ctx,
			params: &CUEParams{Template: `patch: {this is not cue`},
		}
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cancelled"))
		Expect(err.Error()).ToNot(ContainSubstring("invalid template"))
	})
})

var _ = Describe("compositePostRenderer", func() {

	It("should run renderers in order and feed each output to the next", func() {
		renderer := &compositePostRenderer{
			renderers: []helmPostRenderer{
				newCUERenderer(`patch: metadata: labels: first: "1"`),
				newCUERenderer(`patch: metadata: labels: second: context.resource.metadata.labels.first`),
			},
		}
		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		labels := decodeManifests(result)["Deployment/web"].GetLabels()
		Expect(labels).To(HaveKeyWithValue("first", "1"))
		Expect(labels).To(HaveKeyWithValue("second", "1"))
	})

	It("should surface an error from any renderer in the chain", func() {
		renderer := &compositePostRenderer{
			renderers: []helmPostRenderer{
				newCUERenderer(`patch: {this is not cue`),
				newCUERenderer(`patch: metadata: labels: tier: "backend"`),
			},
		}
		_, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("postRenderFingerprint", func() {

	It("should be empty when nothing is configured", func() {
		// An empty digest must equal the absent label on releases installed
		// before post-rendering existed, so they are not upgraded needlessly.
		Expect(postRenderFingerprint(nil)).To(BeEmpty())
		Expect(postRenderFingerprint(&PostRenderParams{})).To(BeEmpty())
	})

	It("should be empty for configuration that reaches no renderer", func() {
		// Kustomize and Exec are declared in the params but wired to nothing.
		// Fingerprinting them would force an upgrade that renders identical
		// manifests, which is the spurious revision bump dedup exists to avoid.
		Expect(postRenderFingerprint(&PostRenderParams{
			Kustomize: &KustomizeParams{Patches: []interface{}{"anything"}},
		})).To(BeEmpty())
		Expect(postRenderFingerprint(&PostRenderParams{
			Exec: &ExecParams{Command: "cat"},
		})).To(BeEmpty())
	})

	It("should be empty for a blank CUE template", func() {
		// A blank template produces a no-op renderer, so it must not register
		// as a configuration change.
		for _, tmpl := range []string{"", "   ", "\n\t "} {
			Expect(postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: tmpl}})).
				To(BeEmpty(), "template %q should not be fingerprinted", tmpl)
		}
	})

	It("should be empty for a template that can never patch", func() {
		// Non-blank is not the same as doing something. patchResource returns
		// the resource untouched when the template has no patch field, so
		// fingerprinting one of these would force an upgrade that renders
		// byte-identical manifests. This is what "agree with what the renderer
		// actually emits" means in practice.
		for _, tmpl := range []string{
			"// just a comment, nothing to apply\n",
			"// +nothing\n// still nothing\n",
			`notPatch: metadata: labels: a: "1"`,
			`_hidden: {patch: metadata: labels: a: "1"}`,
		} {
			Expect(postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: tmpl}})).
				To(BeEmpty(), "template %q cannot patch and should not be fingerprinted", tmpl)
			Expect(templateCanPatch(tmpl)).To(BeFalse(), "template %q", tmpl)
		}
	})

	It("should fingerprint a template that could patch, however it is written", func() {
		// A guarded patch counts even for a chart that renders nothing it
		// matches: calling it a no-op would skip the upgrade for a chart that
		// does. Same for a patch inside a for body or an embedded struct.
		for _, tmpl := range []string{
			`patch: metadata: labels: a: "1"`,
			`"patch": metadata: labels: a: "1"`,
			"if context.resource.kind == \"Deployment\" {\n\tpatch: spec: replicas: 3\n}",
			"for k, v in {a: \"1\"} {\n\tpatch: metadata: labels: \"\\(k)\": v\n}",
			"{\n\tpatch: metadata: labels: a: \"1\"\n}",
		} {
			Expect(postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: tmpl}})).
				NotTo(BeEmpty(), "template %q could patch and should be fingerprinted", tmpl)
			Expect(templateCanPatch(tmpl)).To(BeTrue(), "template %q", tmpl)
		}
	})

	It("should treat an unparseable template as active", func() {
		// The renderer rejects it at run time; the upgrade has to go ahead for
		// that error to surface rather than being deduped away.
		Expect(templateCanPatch(`this is not cue {{{`)).To(BeTrue())
		Expect(postRenderFingerprint(&PostRenderParams{
			CUE: &CUEParams{Template: `this is not cue {{{`},
		})).NotTo(BeEmpty())
	})

	It("should agree with newPostRenderer about what is active", func() {
		// The renderer and the change detection must never disagree: a config
		// that yields a bare vela renderer must fingerprint empty, and one that
		// yields a chain must fingerprint non-empty.
		cases := []*PostRenderParams{
			nil,
			{},
			{CUE: &CUEParams{Template: "  "}},
			{Kustomize: &KustomizeParams{Patches: []interface{}{"x"}}},
			{CUE: &CUEParams{Template: "// only a comment\n"}},
			{CUE: &CUEParams{Template: `notPatch: metadata: labels: a: "1"`}},
			{CUE: &CUEParams{Template: `patch: metadata: labels: a: "1"`}},
			{CUE: &CUEParams{Template: "if context.resource.kind == \"Deployment\" {\n\tpatch: spec: replicas: 3\n}"}},
		}
		for _, c := range cases {
			renderer := newPostRenderer(context.Background(), c, &ContextParams{AppName: "app"}, "rel", "ns")
			_, chained := renderer.(*compositePostRenderer)
			Expect(postRenderFingerprint(c) != "").To(Equal(chained),
				"fingerprint and renderer disagree for %+v", c)
		}
	})

	It("should be stable for identical configuration", func() {
		a := postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: `patch: metadata: labels: a: "1"`}})
		b := postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: `patch: metadata: labels: a: "1"`}})
		Expect(a).ToNot(BeEmpty())
		Expect(a).To(Equal(b))
	})

	It("should change when the template changes", func() {
		// This is the property that makes a template edit trigger a re-apply:
		// the chart and values are untouched, so the digest is the only signal.
		a := postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: `patch: metadata: labels: a: "1"`}})
		b := postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: `patch: metadata: labels: a: "2"`}})
		Expect(a).ToNot(Equal(b))
	})

	It("should change when post-rendering is added to an existing release", func() {
		Expect(postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: `patch: {}`}})).
			ToNot(Equal(postRenderFingerprint(nil)))
	})

	It("should produce a value Kubernetes accepts as a label", func() {
		// The digest is stamped on the release Secret as postRenderHashLabel, so
		// a value the API server rejects fails the install outright. Nothing
		// else in this suite catches that: Helm's in-memory storage driver does
		// not validate labels, which is how a full sha256 hex digest, 64
		// characters against a cap of 63, passed every test here and still
		// broke every install on a real cluster.
		for _, tmpl := range []string{
			`patch: metadata: labels: a: "1"`,
			"if context.resource.kind == \"Deployment\" {\n\tpatch: spec: replicas: 3\n}",
			`this is not cue {{{`,
			// A long template, to show the width comes from the digest and not
			// from the configuration being digested.
			strings.Repeat("// a long template\n", 500) + `patch: {}`,
		} {
			fp := postRenderFingerprint(&PostRenderParams{CUE: &CUEParams{Template: tmpl}})
			Expect(fp).ToNot(BeEmpty(), "template %q", tmpl)
			Expect(validation.IsValidLabelValue(fp)).To(BeEmpty(), "template %q", tmpl)
		}
		// The fallback digest and the removal sentinel reach the same label.
		Expect(validation.IsValidLabelValue(postRenderFingerprintUnavailable)).To(BeEmpty())
		Expect(validation.IsValidLabelValue(helmLabelDelete)).To(BeEmpty())
		// And the key itself has to be acceptable.
		Expect(validation.IsQualifiedName(postRenderHashLabel)).To(BeEmpty())
	})
})

var _ = Describe("newPostRenderer", func() {

	It("should return the bare vela renderer when no post-rendering is configured", func() {
		for _, postRender := range []*PostRenderParams{nil, {}} {
			renderer := newPostRenderer(context.Background(), postRender, &ContextParams{AppName: "app"}, "rel", "ns")
			Expect(renderer).To(BeAssignableToTypeOf(&velaLabelPostRenderer{}))
		}
	})

	It("should chain the CUE renderer ahead of the vela renderer", func() {
		renderer := newPostRenderer(context.Background(),
			&PostRenderParams{CUE: &CUEParams{Template: `patch: metadata: labels: tier: "backend"`}},
			&ContextParams{AppName: "my-app", AppNamespace: "my-app-ns", Name: "my-component"},
			"my-release", "test-ns")

		composite, ok := renderer.(*compositePostRenderer)
		Expect(ok).To(BeTrue())
		Expect(composite.renderers).To(HaveLen(2))
		Expect(composite.renderers[0]).To(BeAssignableToTypeOf(&cuePostRenderer{}))
		Expect(composite.renderers[1]).To(BeAssignableToTypeOf(&velaLabelPostRenderer{}))
	})

	It("should apply vela ownership labels after the user patch, so they cannot be overwritten", func() {
		renderer := newPostRenderer(context.Background(),
			&PostRenderParams{CUE: &CUEParams{Template: `patch: metadata: labels: "app.oam.dev/name": "hijacked"`}},
			&ContextParams{AppName: "my-app", AppNamespace: "my-app-ns", Name: "my-component"},
			"my-release", "test-ns")

		result, err := renderer.Run(bytes.NewBufferString(twoResourceManifest))
		Expect(err).ShouldNot(HaveOccurred())

		labels := decodeManifests(result)["Deployment/web"].GetLabels()
		Expect(labels["app.oam.dev/name"]).To(Equal("my-app"))
	})
})
