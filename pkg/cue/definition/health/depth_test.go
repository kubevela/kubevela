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

package health

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/oam-dev/kubevela/pkg/cue/nesting"
)

// A definition stored before admission checked the depth of its status
// snippets may carry one deep enough to overflow CUE's parser, which is fatal
// to the controller. Each is refused before it is compiled: the evaluation
// fails with the depth error, which the status message carries.
var _ = Describe("status snippets nested too deeply", func() {
	deep := "_x: " + strings.Repeat("[", nesting.MaxDepth+1) + strings.Repeat("]", nesting.MaxDepth+1)
	ready := func() map[string]interface{} {
		return objectsContext(bucket("photos", readyCond("True", "")), nil)
	}

	It("fails the health check of a deep healthPolicy", func() {
		res, err := GetStatus(ready(), &StatusRequest{Health: "isHealth: true\n" + deep})
		Expect(err).To(MatchError(ContainSubstring("healthPolicy: CUE is nested deeper than 1000 levels")))
		Expect(res.Healthy).To(BeFalse())
		Expect(res.Message).To(Equal("healthPolicy: CUE is nested deeper than 1000 levels"))
	})

	It("fails CheckHealth on a deep healthPolicy", func() {
		healthy, err := CheckHealth(ready(), "isHealth: true\n"+deep, nil)
		Expect(err).To(MatchError(ContainSubstring("healthPolicy: CUE is nested deeper than 1000 levels")))
		Expect(healthy).To(BeFalse())
	})

	It("fails the message of a deep customStatus", func() {
		res, err := GetStatus(ready(), &StatusRequest{Health: "isHealth: true", Custom: "message: \"fine\"\n" + deep})
		Expect(err).To(MatchError(ContainSubstring("customStatus: CUE is nested deeper than 1000 levels")))
		Expect(res.Healthy).To(BeTrue())
		Expect(res.Message).To(Equal("customStatus: CUE is nested deeper than 1000 levels"))
	})

	It("fails the details of a deep details snippet", func() {
		res, err := GetStatus(ready(), &StatusRequest{Health: "isHealth: true", Details: "zone: \"a\"\n" + deep})
		Expect(err).To(MatchError(ContainSubstring("details: CUE is nested deeper than 1000 levels")))
		Expect(res.Healthy).To(BeTrue())
		Expect(res.Details).To(BeEmpty())
		Expect(res.Message).To(Equal("details: CUE is nested deeper than 1000 levels"))
	})
})
