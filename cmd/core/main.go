/*
Copyright 2021 The KubeVela Authors.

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

package main

import (
	"os"

	"github.com/oam-dev/kubevela/cmd/core/app"
	"github.com/oam-dev/kubevela/pkg/utils/subproc"
)

func main() {
	// A child started to evaluate an admission template under a budget runs
	// its op and exits here, before any flag parsing or controller setup.
	subproc.MaybeRunChild()
	// This binary is the child, so the webhook handlers may spawn it. The
	// child self-test starts once the flags are applied
	// (AdmissionEvalOptions.SyncToAdmissionEvalGlobals).
	subproc.Enable()

	command := app.NewCoreCommand()
	if err := command.Execute(); err != nil {
		os.Exit(1)
	}
}
