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

package utils

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

var _ = Describe("NextAppRevision", func() {
	app := func(latest int64) *v1beta1.Application {
		a := &v1beta1.Application{}
		a.Name = "myapp"
		if latest > 0 {
			a.Status.LatestRevision = &common.Revision{Name: ConstructRevisionName("myapp", latest), Revision: latest}
		}
		return a
	}

	It("starts at 1", func() {
		name, num := NextAppRevision(app(0), nil)
		Expect(name).To(Equal("myapp-v1"))
		Expect(num).To(Equal(int64(1)))
	})

	It("follows the latest revision when it is the highest", func() {
		name, _ := NextAppRevision(app(2), []string{"myapp-v1", "myapp-v2"})
		Expect(name).To(Equal("myapp-v3"))
	})

	It("never reuses a number when the latest revision points back at an older one", func() {
		// The app was edited back to the spec of v1, so the latest revision is
		// v1 again while v2 and v3 still exist.
		name, num := NextAppRevision(app(1), []string{"myapp-v1", "myapp-v2", "myapp-v3"})
		Expect(name).To(Equal("myapp-v4"))
		Expect(num).To(Equal(int64(4)))
	})

	It("ignores names that are not this app's revisions", func() {
		name, _ := NextAppRevision(app(1), []string{"myapp-v1", "myapp-v9-backup", "other-v7", "myapp-vx"})
		Expect(name).To(Equal("myapp-v2"))
	})

	It("returns nothing for a nil app", func() {
		name, num := NextAppRevision(nil, []string{"myapp-v3"})
		Expect(name).To(BeEmpty())
		Expect(num).To(BeZero())
	})
})
