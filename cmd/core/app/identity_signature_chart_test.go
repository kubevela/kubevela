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
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v3/pkg/chartutil"
)

const admissionPolicyAPI = "admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy"

var _ = Describe("The chart's identity signature settings", func() {
	// withPolicies is a cluster that serves ValidatingAdmissionPolicy, without is one that does not.
	withPolicies := append(chartutil.VersionSet{admissionPolicyAPI}, chartutil.DefaultVersionSet...)
	var without chartutil.VersionSet
	for _, version := range chartutil.DefaultVersionSet {
		if version != admissionPolicyAPI {
			without = append(without, version)
		}
	}
	// manifests renders the chart with values for a cluster that serves apiVersions, and joins
	// every manifest together.
	manifests := func(values map[string]interface{}, apiVersions chartutil.VersionSet) (string, error) {
		rendered, err := renderFor(values, apiVersions)
		joined := make([]string, 0, len(rendered))
		for _, manifest := range rendered {
			joined = append(joined, manifest)
		}
		return strings.Join(joined, "\n---\n"), err
	}
	authentication := func(extra map[string]interface{}) map[string]interface{} {
		values := map[string]interface{}{"enabled": true}
		for k, v := range extra {
			values[k] = v
		}
		return map[string]interface{}{"authentication": values}
	}

	It("leaves identity verification off unless asked for", func() {
		out, err := manifests(authentication(nil), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("--feature-gates=VerifyApplicationIdentity=false"))
	})

	It("turns identity verification on when asked", func() {
		out, err := manifests(authentication(map[string]interface{}{"verifyIdentity": true}), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("--feature-gates=VerifyApplicationIdentity=true"))
	})

	It("renders with the values of a release older than these settings", func() {
		out, err := manifests(authentication(map[string]interface{}{"verifyIdentity": nil, "protectIdentityKeys": nil}), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("--feature-gates=VerifyApplicationIdentity=false"))
		Expect(out).To(ContainSubstring("kind: ValidatingAdmissionPolicy\n"), "the keys are guarded unless that is declined")
	})

	It("lets only vela-core write the identity signing keys", func() {
		out, err := manifests(authentication(nil), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("kind: ValidatingAdmissionPolicy\n"))
		Expect(out).To(ContainSubstring("kind: ValidatingAdmissionPolicyBinding\n"))
		Expect(out).To(ContainSubstring("vela-core-identity-keys"))
		Expect(out).To(ContainSubstring(`operations: ["CREATE", "UPDATE", "DELETE"]`))
		Expect(out).To(ContainSubstring("system:serviceaccount:vela-system:kubevela-vela-core"))
	})

	It("asks the webhook for Applications to be called again when a later webhook changes the object", func() {
		out, err := manifests(authentication(nil), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("reinvocationPolicy: IfNeeded"))
	})

	It("has no policy for the keys on a cluster that serves none", func() {
		out, err := manifests(authentication(nil), without)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).NotTo(ContainSubstring("kind: ValidatingAdmissionPolicy\n"))
	})

	It("refuses identity verification on a cluster that cannot guard the keys, unless the guard is declined", func() {
		_, err := manifests(authentication(map[string]interface{}{"verifyIdentity": true}), without)
		Expect(err).To(MatchError(ContainSubstring("authentication.protectIdentityKeys")))

		_, err = manifests(authentication(map[string]interface{}{"verifyIdentity": true, "protectIdentityKeys": false}), without)
		Expect(err).NotTo(HaveOccurred())
	})

	It("renders none of it while authentication is off, and no policy for the keys when that is declined", func() {
		out, err := manifests(nil, withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).NotTo(ContainSubstring("kind: ValidatingAdmissionPolicy\n"))
		Expect(out).NotTo(ContainSubstring("VerifyApplicationIdentity"))
		Expect(out).NotTo(ContainSubstring("reinvocationPolicy"))

		out, err = manifests(authentication(map[string]interface{}{"protectIdentityKeys": false}), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).NotTo(ContainSubstring("kind: ValidatingAdmissionPolicy\n"))
	})
	It("says in the notes, with authentication on, that an uninstall leaves the keys behind and when to turn verification on", func() {
		rendered, err := renderFor(authentication(nil), withPolicies)
		Expect(err).NotTo(HaveOccurred())
		notes := rendered["vela-core/templates/NOTES.txt"]
		Expect(notes).To(ContainSubstring("kubectl -n vela-system delete configmap vela-core-identity-keys"))
		Expect(notes).To(ContainSubstring("kubevela_application_identity_unverified"))
		Expect(notes).To(ContainSubstring("read the maximum across the vela-core pods"))

		rendered, err = renderFor(nil, withPolicies)
		Expect(err).NotTo(HaveOccurred())
		Expect(rendered["vela-core/templates/NOTES.txt"]).NotTo(ContainSubstring("vela-core-identity-keys"))
	})
})
