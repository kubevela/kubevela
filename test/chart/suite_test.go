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

package chart_test

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"
)

func TestChart(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "vela-core chart render")
}

const chartPath = "../../charts/vela-core"

type object map[string]interface{}

func (o object) kind() string { s, _ := o["kind"].(string); return s }

func (o object) meta(key string) string {
	m, _ := o["metadata"].(map[string]interface{})
	s, _ := m[key].(string)
	return s
}

// render runs helm template on the vela-core chart and returns the output and helm's error,
// if any. It fails the spec when helm is not on the PATH: these tests must not pass by skipping.
func render(release string, sets ...string) (string, error) {
	helm, err := exec.LookPath("helm")
	Expect(err).NotTo(HaveOccurred(), "helm must be on the PATH to run the chart render tests")
	args := []string{"template", release, chartPath, "--namespace", "vela-system"}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(helm, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stderr.String(), err
	}
	return stdout.String(), nil
}

// objects renders the chart, expects success and decodes every document.
func objects(release string, sets ...string) []object {
	out, err := render(release, sets...)
	Expect(err).NotTo(HaveOccurred(), out)
	var objs []object
	for _, doc := range strings.Split(out, "\n---") {
		var o object
		Expect(yaml.Unmarshal([]byte(doc), &o)).To(Succeed(), doc)
		if o != nil && o.kind() != "" {
			objs = append(objs, o)
		}
	}
	return objs
}

func find(objs []object, kind, namespace, name string) object {
	for _, o := range objs {
		if o.kind() == kind && o.meta("name") == name && o.meta("namespace") == namespace {
			return o
		}
	}
	return nil
}

func get(objs []object, kind, namespace, name string) object {
	o := find(objs, kind, namespace, name)
	Expect(o).NotTo(BeNil(), "%s %s/%s not rendered", kind, namespace, name)
	return o
}

type rule struct {
	APIGroups     []string `json:"apiGroups"`
	Resources     []string `json:"resources"`
	ResourceNames []string `json:"resourceNames"`
	Verbs         []string `json:"verbs"`
}

type subject struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

func convert(in interface{}, out interface{}) {
	b, err := yaml.Marshal(in)
	Expect(err).NotTo(HaveOccurred())
	Expect(yaml.Unmarshal(b, out)).To(Succeed())
}

func rules(o object) []rule {
	var rs []rule
	convert(o["rules"], &rs)
	return rs
}

// rulesFor returns the rules of o that name resource in the core group.
func rulesFor(o object, resource string) []rule {
	var out []rule
	for _, r := range rules(o) {
		for _, res := range r.Resources {
			if res == resource {
				out = append(out, r)
			}
		}
	}
	return out
}

func subjects(o object) []subject {
	var ss []subject
	convert(o["subjects"], &ss)
	return ss
}

func roleRef(o object) string {
	m, _ := o["roleRef"].(map[string]interface{})
	s, _ := m["name"].(string)
	return s
}

func podServiceAccount(deploy object) string {
	var d struct {
		Spec struct {
			Template struct {
				Spec struct {
					ServiceAccountName string `json:"serviceAccountName"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	convert(deploy, &d)
	return d.Spec.Template.Spec.ServiceAccountName
}
