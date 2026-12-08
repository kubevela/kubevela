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
	"context"
	"fmt"
	"reflect"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("per-release state on the provider", func() {
	// The provider is a process-wide singleton and release names, namespaces and manifests are
	// tenant-chosen, so any per-release state it keeps must be bounded and released. A plain Go
	// map on the provider is neither: every per-key store belongs in a bounded LRU.
	It("holds no plain map fields", func() {
		t := reflect.TypeOf(Provider{})
		for i := range t.NumField() {
			f := t.Field(i)
			Expect(f.Type.Kind()).NotTo(Equal(reflect.Map),
				"Provider.%s is an unbounded map; keep per-release state in a bounded store", f.Name)
		}
	})

	It("installs many distinct releases without retaining their manifests", func() {
		cfg := fakeActionConfig()
		p := installProviderWithFake(cfg)
		for i := range 50 {
			_, _, _, err := p.installOrUpgradeChart(context.Background(), minimalChart("c", "1.0.0"),
				fmt.Sprintf("rel-%d", i), "ns", map[string]interface{}{}, nil, nil)
			Expect(err).NotTo(HaveOccurred())
		}
		v := reflect.ValueOf(p).Elem()
		for i := range v.NumField() {
			if v.Field(i).Kind() == reflect.Map {
				Expect(v.Field(i).Len()).To(BeZero(), "Provider.%s grew with the releases installed", v.Type().Field(i).Name)
			}
		}
	})
})
