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

package e2e_multicluster_test

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// The shipped configmap-local source with from: placement reads the cluster the
// component is rendered for. Both clusters hold a ConfigMap of the same name in
// the placement namespace, with a value naming the cluster, so a read answered
// by the hub for the worker's render, or a hub value served from the cache to
// the worker, shows up as the wrong value rather than a failure.
var _ = Describe("Sources read the cluster a component is placed on", func() {
	var namespace string
	var hubCtx context.Context
	var workerCtx context.Context

	BeforeEach(func() {
		hubCtx, workerCtx, namespace = initializeContextAndNamespace()
	})

	AfterEach(func() {
		cleanUpNamespace(hubCtx, workerCtx, namespace)
		// Source cache entries live in vela-system, labelled with the namespace
		// they were rendered for.
		Expect(k8sClient.DeleteAllOf(hubCtx, &corev1.Secret{}, client.InNamespace("vela-system"),
			client.MatchingLabels{apitypes.LabelSourceContextPrefix + "namespace": namespace})).Should(Succeed())
	})

	It("configmap-local from: placement reads the worker's ConfigMap for the worker's render", func() {
		settings := func(team string) *corev1.ConfigMap {
			return &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "team-settings", Namespace: namespace},
				Data:       map[string]string{"team": team},
			}
		}
		Expect(k8sClient.Create(hubCtx, settings("hub-team-a"))).Should(Succeed())
		Expect(k8sClient.Create(workerCtx, settings("spoke-team-a"))).Should(Succeed())

		app := &v1beta1.Application{}
		Expect(yaml.Unmarshal([]byte(strings.NewReplacer("NAMESPACE", namespace, "WORKER", WorkerClusterName).Replace(`
metadata: {name: source-placement}
spec:
  sources:
    - {name: settings, type: configmap-local, properties: {name: team-settings, from: placement}}
  components:
    - name: reader
      type: k8s-objects
      properties:
        objects:
          - {apiVersion: v1, kind: ConfigMap, metadata: {name: mc-team}, data: {team: '$(source.settings.data.team)'}}
  policies:
    - {name: both, type: topology, properties: {clusters: ["local", "WORKER"], namespace: NAMESPACE}}
  workflow:
    steps:
      - {name: deploy-both, type: deploy, properties: {policies: ["both"]}}
`)), app)).Should(Succeed())
		app.SetNamespace(namespace)
		app.SetAnnotations(map[string]string{oam.AnnotationCelExpressions: "true"})
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Create(hubCtx, app)).Should(Succeed())
		}).WithTimeout(10 * time.Second).WithPolling(2 * time.Second).Should(Succeed())

		// What the Application reports, so a render that fails says why rather than only that
		// the ConfigMap never appeared.
		appState := func() string {
			cur := &v1beta1.Application{}
			if err := k8sClient.Get(hubCtx, types.NamespacedName{Namespace: namespace, Name: "source-placement"}, cur); err != nil {
				return "application: " + err.Error()
			}
			state := fmt.Sprintf("application phase %s", cur.Status.Phase)
			if cur.Status.Workflow != nil {
				for _, step := range cur.Status.Workflow.Steps {
					state += fmt.Sprintf("; step %s %s %s: %s", step.Name, step.Phase, step.Reason, step.Message)
				}
			}
			for _, src := range cur.Status.Sources {
				state += fmt.Sprintf("; source %+v", src)
			}
			return state
		}
		team := func(ctx context.Context) func() (string, error) {
			return func() (string, error) {
				cm := &corev1.ConfigMap{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: namespace, Name: "mc-team"}, cm); err != nil {
					return "", fmt.Errorf("%w; %s", err, appState())
				}
				return cm.Data["team"], nil
			}
		}
		Eventually(team(hubCtx)).WithTimeout(3*time.Minute).WithPolling(3*time.Second).Should(Equal("hub-team-a"),
			"the hub's render reads the hub")
		Eventually(team(workerCtx)).WithTimeout(3*time.Minute).WithPolling(3*time.Second).Should(Equal("spoke-team-a"),
			"the worker's render reads the worker, not the hub and not the hub's cached value")
	})
})
