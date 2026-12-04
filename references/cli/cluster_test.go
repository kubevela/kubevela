/*
Copyright 2022 The KubeVela Authors.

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

package cli

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var (
	appWithoutTopologyPolicyYaml = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: app-without-policies
  namespace: vela-system
spec:
  components:
    - name: nginx-basic
      type: webservice
      properties:
        image: nginx
`
	appWithTopologyClustersYaml = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: basic-topology
  namespace: default
spec:
  components:
    - name: nginx-basic
      type: webservice
      properties:
        image: nginx
  policies:
    - name: topology-hangzhou-clusters
      type: topology
      properties:
        clusters: ["hangzhou-1", "hangzhou-2"]
`
	appWithTopologyClusterLabelSelectorYaml = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: region-selector
  namespace: vela-system
spec:
  components:
    - name: nginx-basic
      type: webservice
      properties:
        image: nginx
  policies:
    - name: topology-hangzhou-clusters
      type: topology
      properties:
        clusterLabelSelector:
          region: hangzhou
`
	appWithEmptyTopologyClusterLabelSelectorYaml = `
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: empty-cluster-selector
  namespace: default
spec:
  components:
    - name: nginx-basic
      type: webservice
      properties:
        image: nginx
  policies:
    - name: topology-hangzhou-clusters
      type: topology
      properties:
        clusterLabelSelector: {}
`
)

var _ = Describe("Test updateAppsWithTopologyPolicy", func() {

	var _ = When("app does not have topology policy", func() {
		It("app should not have publish version annotation set", func() {
			err := createApplication(appWithoutTopologyPolicyYaml)
			Expect(err).Should(BeNil())

			cmd := &cobra.Command{}
			err = updateAppsWithTopologyPolicy(context.Background(), cmd, k8sClient)
			Expect(err).Should(BeNil())

			matched, err := hasPublishVersionAnnotation("app-without-policies", "vela-system")
			Expect(err).Should(BeNil())
			Expect(matched).Should(BeFalse())
		})
	})

	var _ = When("app has topology policy without clusterLabelSelector", func() {
		It("app should not have publish version annotation set", func() {
			err := createApplication(appWithTopologyClustersYaml)
			Expect(err).Should(BeNil())

			cmd := &cobra.Command{}
			err = updateAppsWithTopologyPolicy(context.Background(), cmd, k8sClient)
			Expect(err).Should(BeNil())

			matched, err := hasPublishVersionAnnotation("basic-topology", "default")
			Expect(err).Should(BeNil())
			Expect(matched).Should(BeFalse())
		})
	})

	var _ = When("app has topology policy with clusterLabelSelector", func() {
		It("app should have publish version annotation set", func() {
			err := createApplication(appWithTopologyClusterLabelSelectorYaml)
			Expect(err).Should(BeNil())

			cmd := &cobra.Command{}
			err = updateAppsWithTopologyPolicy(context.Background(), cmd, k8sClient)
			Expect(err).Should(BeNil())

			matched, err := hasPublishVersionAnnotation("region-selector", "vela-system")
			Expect(err).Should(BeNil())
			Expect(matched).Should(BeTrue())
		})
	})

	var _ = When("app has topology policy with empty clusterLabelSelector", func() {
		It("app should have publish version annotation set", func() {
			err := createApplication(appWithEmptyTopologyClusterLabelSelectorYaml)
			Expect(err).Should(BeNil())

			cmd := &cobra.Command{}
			err = updateAppsWithTopologyPolicy(context.Background(), cmd, k8sClient)
			Expect(err).Should(BeNil())

			matched, err := hasPublishVersionAnnotation("empty-cluster-selector", "default")
			Expect(err).Should(BeNil())
			Expect(matched).Should(BeTrue())
		})
	})

	// An Application being deleted cannot change: the webhook refuses the update, which
	// would otherwise fail the whole cluster join.
	var _ = When("app with clusterLabelSelector is being deleted", func() {
		It("app should be left alone", func() {
			app := v1beta1.Application{}
			Expect(yaml.Unmarshal([]byte(appWithTopologyClusterLabelSelectorYaml), &app)).Should(Succeed())
			app.Name = "terminating-region-selector"
			app.Finalizers = []string{"example.com/hold"}
			Expect(k8sClient.Create(context.Background(), &app)).Should(Succeed())
			Expect(k8sClient.Delete(context.Background(), &app)).Should(Succeed())
			DeferCleanup(func() {
				live := &v1beta1.Application{}
				if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: app.Name, Namespace: app.Namespace}, live); err == nil {
					live.Finalizers = nil
					Expect(k8sClient.Update(context.Background(), live)).Should(Succeed())
				}
			})

			cmd := &cobra.Command{}
			Expect(updateAppsWithTopologyPolicy(context.Background(), cmd, k8sClient)).Should(Succeed())

			matched, err := hasPublishVersionAnnotation(app.Name, app.Namespace)
			Expect(err).Should(BeNil())
			Expect(matched).Should(BeFalse())
		})
	})

	var _ = When("app with clusterLabelSelector starts deleting after it was listed", func() {
		It("the refused update is skipped, not returned", func() {
			app := v1beta1.Application{}
			Expect(yaml.Unmarshal([]byte(appWithTopologyClusterLabelSelectorYaml), &app)).Should(Succeed())
			app.Name = "deleted-after-list"
			app.Finalizers = []string{"example.com/hold"}
			Expect(k8sClient.Create(context.Background(), &app)).Should(Succeed())
			DeferCleanup(func() {
				live := &v1beta1.Application{}
				if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: app.Name, Namespace: app.Namespace}, live); err == nil {
					live.Finalizers = nil
					Expect(k8sClient.Update(context.Background(), live)).Should(Succeed())
				}
			})
			cli := &deletingOnUpdate{Client: k8sClient, name: app.Name, refusal: func() error {
				return apierrors.NewForbidden(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), app.Name, fmt.Errorf("is being deleted"))
			}}
			Expect(updateAppsWithTopologyPolicy(context.Background(), &cobra.Command{}, cli)).Should(Succeed())
			Expect(cli.updates).Should(Equal(1))
			Expect(isTerminating(app.Name, app.Namespace)).Should(BeTrue())
		})
	})

	var _ = When("app with clusterLabelSelector starts deleting during the last conflict retry", func() {
		It("the conflict is skipped, not returned", func() {
			app := v1beta1.Application{}
			Expect(yaml.Unmarshal([]byte(appWithTopologyClusterLabelSelectorYaml), &app)).Should(Succeed())
			app.Name = "deleted-on-last-retry"
			app.Finalizers = []string{"example.com/hold"}
			Expect(k8sClient.Create(context.Background(), &app)).Should(Succeed())
			DeferCleanup(releaseApplication, app.Name, app.Namespace)
			cli := &deletingOnUpdate{Client: k8sClient, name: app.Name, deleteOn: 5, refusal: func() error {
				return apierrors.NewConflict(v1beta1.SchemeGroupVersion.WithResource("applications").GroupResource(), app.Name, fmt.Errorf("modified"))
			}}
			Expect(updateAppsWithTopologyPolicy(context.Background(), &cobra.Command{}, cli)).Should(Succeed())
			Expect(cli.updates).Should(Equal(5))
			Expect(isTerminating(app.Name, app.Namespace)).Should(BeTrue())
		})
	})

	var _ = When("app being deleted has a topology policy that cannot be read", func() {
		It("app is skipped before its policies are read", func() {
			app := v1beta1.Application{}
			Expect(yaml.Unmarshal([]byte(appWithTopologyClusterLabelSelectorYaml), &app)).Should(Succeed())
			app.Name = "terminating-bad-policy"
			app.Finalizers = []string{"example.com/hold"}
			app.Spec.Policies[0].Properties.Raw = []byte(`{"clusterLabelSelector":"not-a-map"}`)
			Expect(k8sClient.Create(context.Background(), &app)).Should(Succeed())
			Expect(k8sClient.Delete(context.Background(), &app)).Should(Succeed())
			DeferCleanup(releaseApplication, app.Name, app.Namespace)

			Expect(updateAppsWithTopologyPolicy(context.Background(), &cobra.Command{}, k8sClient)).Should(Succeed())
		})
	})

})

// deletingOnUpdate answers updates of the named Application with refusal, deleting it on update
// number deleteOn (the first when zero), as admission refuses an update to one being deleted.
type deletingOnUpdate struct {
	client.Client
	name     string
	deleteOn int
	refusal  func() error
	updates  int
}

func (c *deletingOnUpdate) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if obj.GetName() != c.name {
		return c.Client.Update(ctx, obj, opts...)
	}
	c.updates++
	if c.updates == max(c.deleteOn, 1) {
		if err := c.Client.Delete(ctx, obj.DeepCopyObject().(client.Object)); err != nil {
			return err
		}
	}
	return c.refusal()
}

func isTerminating(name, namespace string) bool {
	app := &v1beta1.Application{}
	Expect(k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: namespace}, app)).Should(Succeed())
	return app.DeletionTimestamp != nil
}

// releaseApplication removes a test Application's finalizers so its deletion can finish.
func releaseApplication(name, namespace string) {
	live := &v1beta1.Application{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: namespace}, live); err == nil {
		live.Finalizers = nil
		Expect(k8sClient.Update(context.Background(), live)).Should(Succeed())
	}
}

func createApplication(appYaml string) error {
	app := v1beta1.Application{}
	if err := yaml.Unmarshal([]byte(appYaml), &app); err != nil {
		return fmt.Errorf("unmarshal error for yaml %s: %w", appYaml, err)
	}
	if err := k8sClient.Create(context.Background(), &app); err != nil {
		return fmt.Errorf("error in creating app %s in namespace %s: %w", app.Name, app.Namespace, err)
	}
	return nil
}

func hasPublishVersionAnnotation(name, namespace string) (bool, error) {
	app := &v1beta1.Application{}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name, Namespace: namespace}, app); err != nil {
		return false, fmt.Errorf("error in getting application %s in namespace %s: %w", name, namespace, err)
	}
	annotations := app.GetAnnotations()
	if annotations != nil && annotations[oam.AnnotationPublishVersion] != "" {
		return true, nil
	}
	return false, nil
}
