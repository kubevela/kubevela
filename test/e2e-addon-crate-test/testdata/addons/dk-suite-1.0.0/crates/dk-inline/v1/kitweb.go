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

package v1

import "github.com/oam-dev/kubevela/pkg/definition/defkit"

// Kitweb writes a ConfigMap named after the component, recording the
// message and which crate's Go compiled it.
func Kitweb() *defkit.ComponentDefinition {
	message := defkit.String("message")
	return defkit.NewComponent("kitweb").
		Description("A ConfigMap carrying message, from a DefKit crate.").
		Workload("v1", "ConfigMap").
		Params(message).
		Template(func(tpl *defkit.Template) {
			tpl.Output(defkit.NewResource("v1", "ConfigMap").
				Set("metadata.name", defkit.VelaCtx().Name()).
				Set("data.message", message).
				Set("data.compiled", defkit.Lit("dk-inline")))
		})
}
