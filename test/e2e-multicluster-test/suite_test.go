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

package e2e_multicluster_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2/textlogger"
	"k8s.io/utils/strings/slices"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubevela/pkg/multicluster"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	multicluster2 "github.com/oam-dev/kubevela/pkg/multicluster"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
	"github.com/oam-dev/kubevela/references/cli"
)

const WorkerClusterName = "cluster-worker"

// WorkerClusterKubeConfigPath is the kubeconfig the worker cluster joins with:
// E2E_WORKER_KUBECONFIG, else /tmp/worker.kubeconfig.
var WorkerClusterKubeConfigPath = func() string {
	if path := os.Getenv("E2E_WORKER_KUBECONFIG"); path != "" {
		return path
	}
	return "/tmp/worker.kubeconfig"
}()

// directToWorker sends the specs' own requests for the worker straight to it: the hub's
// credential for a dispatch-only cluster writes Components and payloads alone, and the specs set
// up and inspect much more. The controllers under test still go through the hub.
func directToWorker(hub client.Client) client.Client {
	direct := os.Getenv("E2E_WORKER_DIRECT_KUBECONFIG")
	if direct == "" {
		direct = WorkerClusterKubeConfigPath
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", direct)
	Expect(err).Should(Succeed())
	worker, err := client.NewWithWatch(cfg, client.Options{Scheme: common.Scheme})
	Expect(err).Should(Succeed())
	pick := func(ctx context.Context) client.WithWatch {
		if cluster, ok := multicluster.ClusterFrom(ctx); ok && cluster == WorkerClusterName {
			return worker
		}
		return nil
	}
	return interceptor.NewClient(hubWithWatch{hub}, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if w := pick(ctx); w != nil {
				return w.Get(ctx, key, obj, opts...)
			}
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if w := pick(ctx); w != nil {
				return w.List(ctx, list, opts...)
			}
			return c.List(ctx, list, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if w := pick(ctx); w != nil {
				return w.Create(ctx, obj, opts...)
			}
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if w := pick(ctx); w != nil {
				return w.Update(ctx, obj, opts...)
			}
			return c.Update(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if w := pick(ctx); w != nil {
				return w.Patch(ctx, obj, patch, opts...)
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if w := pick(ctx); w != nil {
				return w.Delete(ctx, obj, opts...)
			}
			return c.Delete(ctx, obj, opts...)
		},
	})
}

// hubWithWatch lets the hub's client be intercepted; the specs never watch.
type hubWithWatch struct{ client.Client }

func (hubWithWatch) Watch(context.Context, client.ObjectList, ...client.ListOption) (watch.Interface, error) {
	return nil, fmt.Errorf("not supported")
}

// joinWorker joins the worker. With E2E_DISPATCH_ONLY=true it joins with --dispatch-only, over
// E2E_WORKER_DIRECT_KUBECONFIG when set (the join kubeconfig's in-network address may not be
// reachable from here), then has the hub use the join kubeconfig's address.
func joinWorker() {
	if os.Getenv("E2E_DISPATCH_ONLY") != "true" {
		_, err := execCommand("cluster", "join", WorkerClusterKubeConfigPath, "--name", WorkerClusterName, "-y")
		Expect(err).Should(Succeed())
		return
	}
	direct := os.Getenv("E2E_WORKER_DIRECT_KUBECONFIG")
	if direct == "" {
		direct = WorkerClusterKubeConfigPath
	}
	out, err := execCommand("cluster", "join", direct, "--name", WorkerClusterName, "--dispatch-only", "-y")
	Expect(err).Should(Succeed(), out)
	joined, err := clientcmd.LoadFromFile(WorkerClusterKubeConfigPath)
	Expect(err).Should(Succeed())
	server := joined.Clusters[joined.Contexts[joined.CurrentContext].Cluster].Server
	secret := &corev1.Secret{}
	Expect(k8sClient.Get(context.Background(), client.ObjectKey{Namespace: "vela-system", Name: WorkerClusterName}, secret)).Should(Succeed())
	Expect(secret.Labels).Should(HaveKeyWithValue(multicluster2.LabelDispatchOnly, "true"))
	secret.Data["endpoint"] = []byte(server)
	Expect(k8sClient.Update(context.Background(), secret)).Should(Succeed())
}

var (
	k8sClient client.Client
	k8sCli    kubernetes.Interface
)

func execCommand(args ...string) (string, error) {
	ioStream, buf := util.NewTestIOStreams()
	command := cli.NewCommandWithIOStreams(ioStream)
	command.SetArgs(args)
	command.SetOut(buf)
	command.SetErr(buf)
	err := command.Execute()
	return buf.String(), err
}

func TestMulticluster(t *testing.T) {
	ctrl.SetLogger(textlogger.NewLogger(textlogger.NewConfig()))
	RegisterFailHandler(Fail)
	RunSpecs(t, "KubeVela MultiCluster Test Suite")
}

var _ = BeforeSuite(func() {
	var err error

	// initialize clients
	options := client.Options{Scheme: common.Scheme}
	config := config.GetConfigOrDie()
	config.Wrap(multicluster.NewTransportWrapper())
	k8sClient, err = multicluster.NewClient(config, multicluster.ClientOptions{Options: options})
	Expect(err).Should(Succeed())
	if os.Getenv("E2E_DISPATCH_ONLY") == "true" {
		k8sClient = directToWorker(k8sClient)
	}
	k8sCli, err = kubernetes.NewForConfig(config)
	Expect(err).Should(Succeed())

	// join worker cluster
	joinWorker()
	cv, err := multicluster2.GetVersionInfoFromCluster(context.Background(), WorkerClusterName, config)
	Expect(err).Should(Succeed())
	Expect(cv.Minor).Should(Not(BeEquivalentTo("")))
	Expect(cv.Major).Should(BeEquivalentTo("1"))
	ocv := multicluster2.GetVersionInfoFromObject(context.Background(), k8sClient, WorkerClusterName)
	Expect(ocv).Should(BeEquivalentTo(cv))
})

var _ = AfterSuite(func() {
	holdAddons := []string{"addon-terraform", "addon-fluxcd"}
	Eventually(func(g Gomega) {
		apps := &v1beta1.ApplicationList{}
		g.Expect(k8sClient.List(context.Background(), apps)).Should(Succeed())
		for _, app := range apps.Items {
			if slices.Contains(holdAddons, app.Name) {
				continue
			}
			g.Expect(k8sClient.Delete(context.Background(), app.DeepCopy())).Should(Succeed())
		}
	}, 3*time.Minute).Should(Succeed())
	Eventually(func(g Gomega) {
		// Delete terraform and fluxcd in order
		app := &v1beta1.Application{}
		apps := &v1beta1.ApplicationList{}
		for _, addon := range holdAddons {
			g.Expect(k8sClient.Delete(context.Background(), &v1beta1.Application{ObjectMeta: v1.ObjectMeta{Name: addon, Namespace: types.DefaultKubeVelaNS}})).Should(SatisfyAny(Succeed(), oamutil.NotFoundMatcher{}))
			g.Expect(k8sClient.Get(context.Background(), client.ObjectKey{Name: addon, Namespace: types.DefaultKubeVelaNS}, app)).Should(SatisfyAny(Succeed(), oamutil.NotFoundMatcher{}))
		}
		err := k8sClient.List(context.Background(), apps)
		g.Expect(err, nil)
		g.Expect(len(apps.Items)).Should(Equal(0))
	}, 5*time.Minute).Should(Succeed())
	Eventually(func(g Gomega) {
		_, err := execCommand("cluster", "detach", WorkerClusterName)
		g.Expect(err).Should(Succeed())
	}, time.Minute).Should(Succeed())
})
