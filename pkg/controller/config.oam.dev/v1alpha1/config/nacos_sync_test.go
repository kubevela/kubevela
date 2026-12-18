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

package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	configv1alpha1 "github.com/oam-dev/kubevela/apis/config.oam.dev/v1alpha1"
	apitypes "github.com/oam-dev/kubevela/apis/types"
	legacyconfig "github.com/oam-dev/kubevela/pkg/config"
	"github.com/oam-dev/kubevela/pkg/config/writer"
)

// fakeNacos stands in for the Nacos SDK client behind writer.NewNacosClient. It holds
// what was published, answers reads from it, and fails publishes on request. It is
// reached from the controller's goroutines, so it locks. A fake rather than the gomock
// client because gomock reports through the test's reporter from the calling goroutine,
// and the caller here is the manager.
type fakeNacos struct {
	config_client.IConfigClient
	mu        sync.Mutex
	store     map[string]string
	publishes []vo.ConfigParam
	failing   error // every publish fails with it while set
	refusing  bool  // every publish is refused (false, no error) while set
	reads     int
	built     int
	closed    int
}

func (f *fakeNacos) key(p vo.ConfigParam) string { return p.Group + "/" + p.DataId }

func (f *fakeNacos) GetConfig(p vo.ConfigParam) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.store[f.key(p)], nil
}

func (f *fakeNacos) PublishConfig(p vo.ConfigParam) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.publishes = append(f.publishes, p)
	if f.failing != nil {
		return false, f.failing
	}
	if f.refusing {
		// what the SDK answers a publish the server refuses (wrong credentials): no error
		return false, nil
	}
	f.store[f.key(p)] = p.Content
	return true, nil
}

func (f *fakeNacos) CloseClient() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
}

func (f *fakeNacos) publishCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.publishes)
}

func (f *fakeNacos) lastPublish() vo.ConfigParam {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.publishes[len(f.publishes)-1]
}

func (f *fakeNacos) seed(dataID, group, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store[group+"/"+dataID] = content
}

func (f *fakeNacos) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads + len(f.publishes)
}

func (f *fakeNacos) clientsBuilt() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.built
}

func (f *fakeNacos) clientsClosed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakeNacos) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *fakeNacos) setFailing(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing = err
}

func (f *fakeNacos) setRefusing(refusing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusing = refusing
}

// nacosTemplateCUE is the shape of pkg/config/testdata/mysql-db-nacos.cue with the
// endpoint name substituted: concrete endpoint, metadata from the parameter, properties.
func nacosTemplateCUE(endpoint string) string {
	return nacosTemplateWith(endpoint, "dataId: parameter.dataId\n\t\t\tgroup:  parameter.group")
}

// nacosTemplateWith is nacosTemplateCUE with the metadata block supplied by the caller.
func nacosTemplateWith(endpoint, metadata string) string {
	return fmt.Sprintf(`
template: {
	nacos: {
		endpoint: {
			name:      %q
			namespace: "vela-system"
		}
		format: "properties"
		metadata: {
			%s
		}
		content: parameter.content
	}
	output: {
		apiVersion: "v1"
		kind:       "Secret"
		stringData: {
			dataId: parameter.dataId
		}
	}
	parameter: {
		dataId: string
		group:  *"DEFAULT_GROUP" | string
		content: {
			mysqlHost: string
			mysqlPort: int
		}
	}
}
`, endpoint, metadata)
}

var _ = Describe("Config controller: the template's nacos block", func() {
	ctx := context.Background()
	const ns = "nacos-sync"
	var fake *fakeNacos
	var previousNewClient func(vo.NacosClientParam) (config_client.IConfigClient, error)

	BeforeEach(func() {
		err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
		Expect(client.IgnoreAlreadyExists(err)).Should(Succeed())
		fake = &fakeNacos{store: map[string]string{}}
		previousNewClient = writer.NewNacosClient
		writer.NewNacosClient = func(vo.NacosClientParam) (config_client.IConfigClient, error) {
			fake.mu.Lock()
			fake.built++
			fake.mu.Unlock()
			return fake, nil
		}
	})

	// Each spec's Configs go before the next spec swaps the fake in, so a Config still
	// retrying against Nacos cannot reach the next spec's fake.
	AfterEach(func() {
		var list configv1alpha1.ConfigList
		Expect(k8sClient.List(ctx, &list, client.InNamespace(ns))).Should(Succeed())
		for i := range list.Items {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &list.Items[i]))).Should(Succeed())
		}
		Eventually(func() int {
			Expect(k8sClient.List(ctx, &list, client.InNamespace(ns))).Should(Succeed())
			return len(list.Items)
		}, 30*time.Second, time.Second).Should(Equal(0))
		writer.NewNacosClient = previousNewClient
	})

	// legacyEndpoint is the Secret the 1.11 CLI writes for a config made from the
	// nacos-server template: the catalog labels and the properties under input-properties.
	legacyEndpoint := func(name string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "vela-system",
				Labels: map[string]string{
					apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig,
					apitypes.LabelConfigType:    "nacos-server",
				},
			},
			Data: map[string][]byte{
				legacyconfig.SaveInputPropertiesKey: []byte(`{"servers":[{"ipAddr":"127.0.0.1","port":8848}]}`),
			},
		}
	}

	availableTemplate := func(name, cueScript string) {
		ct := &configv1alpha1.ConfigTemplate{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       configv1alpha1.ConfigTemplateSpec{Template: cueScript},
		}
		Expect(k8sClient.Create(ctx, ct)).Should(Succeed())
		Eventually(func() configv1alpha1.ConfigTemplatePhase {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ct), ct)).Should(Succeed())
			return ct.Status.Phase
		}, 15*time.Second, time.Second).Should(Equal(configv1alpha1.ConfigTemplatePhaseAvailable))
	}

	newConfig := func(name, template string, port int) *configv1alpha1.Config {
		return &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: configv1alpha1.ConfigSpec{
				TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: template, Namespace: ns},
				Properties: rawExtension(map[string]interface{}{
					"dataId":  name,
					"content": map[string]interface{}{"mysqlHost": "db", "mysqlPort": port},
				}),
			},
		}
	}

	nacosSynced := func(cfg *configv1alpha1.Config) func() string {
		return func() string {
			var got configv1alpha1.Config
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
			c := got.Status.GetCondition(configv1alpha1.ConditionNacosSynced)
			return string(c.Status) + "/" + string(c.Reason)
		}
	}

	It("refuses to read an endpoint the template does not name, wherever the Config moved it", func() {
		By("a template admitted before the literal rule, its endpoint namespace left to the parameter with a default")
		parameterized := strings.Replace(nacosTemplateCUE("nacos"), `namespace: "vela-system"`, `namespace: parameter.endpointNs`, 1)
		parameterized = strings.Replace(parameterized, "parameter: {", "parameter: {\n\t\tendpointNs: *\"vela-system\" | string", 1)
		availableTemplate("nc-moved", parameterized)
		moved := newConfig("nc-moved-elsewhere", "nc-moved", 3306)
		moved.Spec.Properties = rawExtension(map[string]interface{}{
			"dataId": "d", "endpointNs": "team-b",
			"content": map[string]interface{}{"mysqlHost": "db", "mysqlPort": 3306},
		})
		Expect(k8sClient.Create(ctx, moved)).Should(Succeed())
		var got configv1alpha1.Config
		eventuallyConfigError(ctx, client.ObjectKeyFromObject(moved), "the nacos endpoint team-b/nacos is outside nacos-sync and vela-system, and is not the one the template names", &got)
		fake.mu.Lock()
		Expect(fake.built).Should(BeZero(), "no Nacos client built: the endpoint was never read")
		fake.mu.Unlock()

		By("the same template rendering its own default keeps working")
		kept := newConfig("nc-moved-default", "nc-moved", 3306)
		Expect(k8sClient.Create(ctx, kept)).Should(Succeed())
		Eventually(func() configv1alpha1.ConfigPhase {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(kept), &got)).Should(Succeed())
			return got.Status.Phase
		}, 15*time.Second, time.Second).Should(Equal(configv1alpha1.ConfigPhaseAvailable))

		By("a legacy ConfigMap template naming an endpoint in another namespace: never reviewed, so refused outright")
		legacyCUE := strings.Replace(nacosTemplateCUE("nacos"), `namespace: "vela-system"`, `namespace: "team-b"`, 1)
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: legacyconfig.TemplateConfigMapNamePrefix + "nc-legacy-far", Namespace: ns,
				Labels: map[string]string{apitypes.LabelConfigCatalog: apitypes.VelaCoreConfig, apitypes.LabelConfigScope: "project"}},
			Data: map[string]string{legacyconfig.SaveTemplateKey: legacyCUE},
		}
		Expect(k8sClient.Create(ctx, cm)).Should(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, cm))).Should(Succeed()) })
		far := newConfig("nc-legacy-far", "nc-legacy-far", 3306)
		Expect(k8sClient.Create(ctx, far)).Should(Succeed())
		eventuallyConfigError(ctx, client.ObjectKeyFromObject(far), "the nacos endpoint team-b/nacos is outside nacos-sync and vela-system", &got)
	})

	It("publishes once, records the hash, and does not publish again for the same spec", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-a"))).Should(Succeed())
		availableTemplate("nc-app-a", nacosTemplateCUE("nacos-a"))
		cfg := newConfig("nc-db-a", "nc-app-a", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		var got configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, &got)
		// Published, or AlreadyCurrent when a reconcile re-ran on a cache that had not seen
		// the status write yet and read its own publish back; the publish count is the proof
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))

		Expect(fake.publishCount()).Should(Equal(1))
		published := fake.lastPublish()
		Expect(published.DataId).Should(Equal("nc-db-a"))
		Expect(published.Group).Should(Equal("DEFAULT_GROUP"))
		Expect(published.Type).Should(Equal("properties"))
		Expect(published.Content).Should(Equal("mysqlHost = db\nmysqlPort = 3306\n"))

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.ExpandedWriter).ShouldNot(BeNil())
		Expect(got.Status.ExpandedWriter.Nacos).ShouldNot(BeNil())
		Expect(got.Status.ExpandedWriter.Nacos.DataID).Should(Equal("nc-db-a"))
		Expect(got.Status.ExpandedWriter.Nacos.Group).Should(Equal("DEFAULT_GROUP"))
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(HaveLen(64))
		Expect(got.Status.ExpandedWriter.Nacos.EndpointHash).Should(HaveLen(64))
		Expect(got.Status.ExpandedWriter.Nacos.Endpoint).Should(Equal(&configv1alpha1.NacosEndpointReference{Name: "nacos-a", Namespace: "vela-system"}))
		Expect(got.Status.ExpandedWriter.Nacos.LastSyncTime).ShouldNot(BeNil())
		hash := got.Status.ExpandedWriter.Nacos.ContentHash
		Expect(got.Status.GetCondition("Synced").Status).Should(Equal(corev1.ConditionTrue))
		Expect(got.Status.ObservedGeneration).Should(Equal(got.Generation), "the status says which spec it describes")
		// one client per sync (each sync reads exactly once), released afterwards
		Expect(fake.clientsBuilt()).Should(Equal(fake.readCount()))
		Expect(fake.clientsClosed()).Should(Equal(fake.clientsBuilt()))

		By("a reconcile with the same spec publishes nothing")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		got.Annotations = map[string]string{"touch": "1"}
		Expect(k8sClient.Update(ctx, &got)).Should(Succeed())
		Consistently(fake.publishCount, 5*time.Second, time.Second).Should(Equal(1))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(Equal(hash))

		By("a properties change publishes once more with the new content and a new hash")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		got.Spec.Properties = rawExtension(map[string]interface{}{
			"dataId":  "nc-db-a",
			"content": map[string]interface{}{"mysqlHost": "db", "mysqlPort": 3307},
		})
		Expect(k8sClient.Update(ctx, &got)).Should(Succeed())
		Eventually(fake.publishCount, 15*time.Second, time.Second).Should(Equal(2))
		Expect(fake.lastPublish().Content).Should(Equal("mysqlHost = db\nmysqlPort = 3307\n"))
		Eventually(func() string {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
			return got.Status.ExpandedWriter.Nacos.ContentHash
		}, 15*time.Second, time.Second).ShouldNot(Equal(hash))
		Consistently(fake.publishCount, 3*time.Second, time.Second).Should(Equal(2))
	})

	It("reads before the first publish and records AlreadyCurrent when the CLI already published the content", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-b"))).Should(Succeed())
		availableTemplate("nc-app-b", nacosTemplateCUE("nacos-b"))
		// what the 1.11 CLI wrote: same pairs, its own order and spacing
		fake.seed("nc-db-b", "DEFAULT_GROUP", "mysqlPort = 3306\nmysqlHost = db\n")
		cfg := newConfig("nc-db-b", "nc-app-b", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("True/AlreadyCurrent"))
		Consistently(fake.publishCount, 3*time.Second, time.Second).Should(Equal(0))

		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseAvailable))
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(HaveLen(64))
		Expect(got.Status.ExpandedWriter.Nacos.LastSyncTime).ShouldNot(BeNil())
	})

	It("reads the endpoint from the Secret a Config CR materialises", func() {
		endpoint := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-c", Namespace: "vela-system"},
			Spec: configv1alpha1.ConfigSpec{
				Properties: rawExtension(map[string]interface{}{
					"servers": []map[string]interface{}{{"ipAddr": "127.0.0.1", "port": 8848}},
				}),
			},
		}
		Expect(k8sClient.Create(ctx, endpoint)).Should(Succeed())
		var gotEndpoint configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(endpoint), configv1alpha1.ConfigPhaseAvailable, &gotEndpoint)

		availableTemplate("nc-app-c", nacosTemplateCUE("nacos-c"))
		cfg := newConfig("nc-db-c", "nc-app-c", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.publishCount()).Should(Equal(1))
	})

	It("reports EndpointNotFound, stays Available, and converges once the endpoint exists", func() {
		availableTemplate("nc-app-d", nacosTemplateCUE("nacos-d"))
		cfg := newConfig("nc-db-d", "nc-app-d", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/EndpointNotFound"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseAvailable))
		Expect(got.Status.SecretRef).ShouldNot(BeNil())
		// the endpoint the template names is recorded while the Config waits, so the
		// endpoint Secret watch finds it by name; no sync has been confirmed yet
		Expect(got.Status.ExpandedWriter).ShouldNot(BeNil())
		Expect(got.Status.ExpandedWriter.Nacos.Endpoint).Should(Equal(&configv1alpha1.NacosEndpointReference{Name: "nacos-d", Namespace: "vela-system"}))
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(BeEmpty())
		Expect(got.Status.ExpandedWriter.Nacos.LastSyncTime).Should(BeNil())
		Expect(got.Status.GetCondition(configv1alpha1.ConditionNacosSynced).Message).Should(ContainSubstring("vela-system/nacos-d"))
		Expect(fake.calls()).Should(Equal(0))

		By("the endpoint appears and the requeue converges")
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-d"))).Should(Succeed())
		Eventually(nacosSynced(cfg), 60*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.publishCount()).Should(Equal(1))
	})

	nacosMessage := func(cfg *configv1alpha1.Config) string {
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		return got.Status.GetCondition(configv1alpha1.ConditionNacosSynced).Message
	}

	endpointSecretMarked := func(name string) func() bool {
		return func() bool {
			var secret corev1.Secret
			Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: name}, &secret)).Should(Succeed())
			return legacyconfig.NacosEndpointMarked(&secret)
		}
	}

	It("refuses a sensitive legacy endpoint Secret until its owner marks it", func() {
		sensitive := legacyEndpoint("nacos-e")
		sensitive.Annotations = map[string]string{apitypes.AnnotationConfigSensitive: "true"}
		Expect(k8sClient.Create(ctx, sensitive)).Should(Succeed())
		availableTemplate("nc-app-e", nacosTemplateCUE("nacos-e"))
		cfg := newConfig("nc-db-e", "nc-app-e", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/EndpointUnreadable"))
		Expect(nacosMessage(cfg)).Should(ContainSubstring("vela-system/nacos-e"))
		Expect(nacosMessage(cfg)).Should(ContainSubstring(apitypes.AnnotationConfigNacosEndpoint))
		Expect(fake.clientsBuilt()).Should(Equal(0), "no client is built from an unmarked sensitive endpoint")
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseAvailable))

		By("the owner marks the Secret and the endpoint Secret watch re-syncs")
		patch := client.MergeFrom(sensitive.DeepCopy())
		sensitive.Annotations[apitypes.AnnotationConfigNacosEndpoint] = "true"
		Expect(k8sClient.Patch(ctx, sensitive, patch)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.publishCount()).Should(Equal(1))
		Expect(fake.lastPublish().Content).Should(Equal("mysqlHost = db\nmysqlPort = 3306\n"))

		By("the owner takes the mark back: a synced Config has no requeue, so only the endpoint Secret watch refuses it")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sensitive), sensitive)).Should(Succeed())
		patch = client.MergeFrom(sensitive.DeepCopy())
		delete(sensitive.Annotations, apitypes.AnnotationConfigNacosEndpoint)
		Expect(k8sClient.Patch(ctx, sensitive, patch)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/EndpointUnreadable"))
	})

	It("takes the marker off the Secret of a Config in Error once its owner removes it", func() {
		props := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-e5-props", Namespace: "vela-system"},
			Data:       map[string][]byte{"properties": []byte(`{"servers":[{"ipAddr":"127.0.0.1","port":8848}]}`)},
		}
		Expect(k8sClient.Create(ctx, props)).Should(Succeed())
		By("an endpoint Config created already marked")
		endpoint := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-e5", Namespace: "vela-system",
				Annotations: map[string]string{apitypes.AnnotationConfigNacosEndpoint: "true"}},
			Spec: configv1alpha1.ConfigSpec{
				PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "nacos-e5-props"}},
			},
		}
		Expect(k8sClient.Create(ctx, endpoint)).Should(Succeed())
		var gotEndpoint configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(endpoint), configv1alpha1.ConfigPhaseAvailable, &gotEndpoint)
		Expect(endpointSecretMarked("nacos-e5")()).Should(BeTrue())
		availableTemplate("nc-app-e5", nacosTemplateCUE("nacos-e5"))
		cfg := newConfig("nc-db-e5", "nc-app-e5", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))

		By("the endpoint Config goes to Error: its properties Secret is gone")
		Expect(k8sClient.Delete(ctx, props)).Should(Succeed())
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(endpoint), configv1alpha1.ConfigPhaseError, &gotEndpoint)

		By("the owner removes the marker: it leaves the Secret, and the consumer is refused")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(endpoint), endpoint)).Should(Succeed())
		cfgPatch := client.MergeFrom(endpoint.DeepCopy())
		delete(endpoint.Annotations, apitypes.AnnotationConfigNacosEndpoint)
		Expect(k8sClient.Patch(ctx, endpoint, cfgPatch)).Should(Succeed())
		Eventually(endpointSecretMarked("nacos-e5"), 15*time.Second, time.Second).Should(BeFalse())
		Eventually(nacosSynced(cfg), 30*time.Second, time.Second).Should(Equal("False/EndpointUnreadable"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(endpoint), &gotEndpoint)).Should(Succeed())
		Expect(gotEndpoint.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseError))
	})

	It("keeps a marked legacy endpoint served through its migration to a Config", func() {
		legacy := legacyEndpoint("nacos-e6")
		delete(legacy.Labels, apitypes.LabelConfigType) // template-less, so the migration needs no template
		legacy.Annotations = map[string]string{
			apitypes.AnnotationConfigSensitive:     "true",
			apitypes.AnnotationConfigNacosEndpoint: "true",
		}
		Expect(k8sClient.Create(ctx, legacy)).Should(Succeed())
		availableTemplate("nc-app-e6", nacosTemplateCUE("nacos-e6"))
		cfg := newConfig("nc-db-e6", "nc-app-e6", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))

		report, err := legacyconfig.NewMigrator(k8sClient).MigrateConfig(ctx, "vela-system", "nacos-e6", legacyconfig.MigrationOptions{})
		Expect(err).Should(Succeed())
		Expect(report.Results[0].Outcome).Should(Equal(legacyconfig.MigrationAdopted))
		var migrated configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKey{Namespace: "vela-system", Name: "nacos-e6"}, configv1alpha1.ConfigPhaseAvailable, &migrated)
		Expect(legacyconfig.NacosEndpointMarked(&migrated)).Should(BeTrue())
		var secret corev1.Secret
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: "nacos-e6"}, &secret)).Should(Succeed())
		Expect(metav1.IsControlledBy(&secret, &migrated)).Should(BeTrue())
		Consistently(endpointSecretMarked("nacos-e6"), 5*time.Second, time.Second).Should(BeTrue())
		Expect(nacosSynced(cfg)()).Should(HavePrefix("True/"))
	})

	It("serves an endpoint Config kept in a Secret only while the Config is marked", func() {
		props := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-e2-props", Namespace: "vela-system"},
			Data:       map[string][]byte{"properties": []byte(`{"servers":[{"ipAddr":"127.0.0.1","port":8848}]}`)},
		}
		Expect(k8sClient.Create(ctx, props)).Should(Succeed())
		endpoint := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-e2", Namespace: "vela-system"},
			Spec: configv1alpha1.ConfigSpec{
				PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "nacos-e2-props"}},
			},
		}
		Expect(k8sClient.Create(ctx, endpoint)).Should(Succeed())
		var gotEndpoint configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(endpoint), configv1alpha1.ConfigPhaseAvailable, &gotEndpoint)
		var endpointSecret corev1.Secret
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: "nacos-e2"}, &endpointSecret)).Should(Succeed())
		Expect(endpointSecret.Annotations).Should(HaveKeyWithValue(apitypes.AnnotationConfigSensitive, "true"), "propertiesFrom always means sensitive")

		availableTemplate("nc-app-e2", nacosTemplateCUE("nacos-e2"))
		cfg := newConfig("nc-db-e2", "nc-app-e2", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/EndpointUnreadable"))
		Expect(nacosMessage(cfg)).Should(ContainSubstring(apitypes.AnnotationConfigNacosEndpoint))

		By("marking the Secret by hand grants nothing: the marker follows the Config")
		patch := client.MergeFrom(endpointSecret.DeepCopy())
		metav1.SetMetaDataAnnotation(&endpointSecret.ObjectMeta, apitypes.AnnotationConfigNacosEndpoint, "true")
		Expect(k8sClient.Patch(ctx, &endpointSecret, patch)).Should(Succeed())
		Eventually(endpointSecretMarked("nacos-e2"), 15*time.Second, time.Second).Should(BeFalse())

		By("the owner marks the Config: the marker reaches its Secret and the endpoint is served")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(endpoint), endpoint)).Should(Succeed())
		cfgPatch := client.MergeFrom(endpoint.DeepCopy())
		metav1.SetMetaDataAnnotation(&endpoint.ObjectMeta, apitypes.AnnotationConfigNacosEndpoint, "true")
		Expect(k8sClient.Patch(ctx, endpoint, cfgPatch)).Should(Succeed())
		Eventually(endpointSecretMarked("nacos-e2"), 15*time.Second, time.Second).Should(BeTrue())
		Eventually(nacosSynced(cfg), 30*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.publishCount()).Should(Equal(1))

		By("the owner removes the marker: the Secret loses it and the endpoint is refused again")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(endpoint), endpoint)).Should(Succeed())
		cfgPatch = client.MergeFrom(endpoint.DeepCopy())
		delete(endpoint.Annotations, apitypes.AnnotationConfigNacosEndpoint)
		Expect(k8sClient.Patch(ctx, endpoint, cfgPatch)).Should(Succeed())
		Eventually(endpointSecretMarked("nacos-e2"), 15*time.Second, time.Second).Should(BeFalse())
		Eventually(nacosSynced(cfg), 30*time.Second, time.Second).Should(Equal("False/EndpointUnreadable"))
		Expect(fake.publishCount()).Should(Equal(1))
	})

	It("does not let a template's output mark the Secret it renders", func() {
		availableTemplate("nc-endpoint-self-marking", `
template: {
	output: {
		apiVersion: "v1"
		kind:       "Secret"
		metadata: annotations: "config.oam.dev/nacos-endpoint": "true"
	}
	parameter: {
		servers: [...{ipAddr: string, port: int}]
	}
}
`)
		props := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-e3-props", Namespace: "vela-system"},
			Data:       map[string][]byte{"properties": []byte(`{"servers":[{"ipAddr":"127.0.0.1","port":8848}]}`)},
		}
		Expect(k8sClient.Create(ctx, props)).Should(Succeed())
		endpoint := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "nacos-e3", Namespace: "vela-system"},
			Spec: configv1alpha1.ConfigSpec{
				TemplateRef:    &configv1alpha1.ConfigTemplateReference{Name: "nc-endpoint-self-marking", Namespace: ns},
				PropertiesFrom: &configv1alpha1.PropertiesReference{SecretRef: configv1alpha1.SecretKeySelector{Name: "nacos-e3-props"}},
			},
		}
		Expect(k8sClient.Create(ctx, endpoint)).Should(Succeed())
		var gotEndpoint configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(endpoint), configv1alpha1.ConfigPhaseAvailable, &gotEndpoint)
		Expect(endpointSecretMarked("nacos-e3")()).Should(BeFalse())
	})

	It("still serves an unmarked endpoint config that is not sensitive", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-e4"))).Should(Succeed())
		availableTemplate("nc-app-e4", nacosTemplateCUE("nacos-e4"))
		cfg := newConfig("nc-db-e4", "nc-app-e4", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.publishCount()).Should(Equal(1))
	})

	It("refuses an endpoint that names a destination the outbound policy blocks, before connecting", func() {
		endpoint := legacyEndpoint("nacos-blocked")
		endpoint.Data[legacyconfig.SaveInputPropertiesKey] = []byte(`{"servers":[{"ipAddr":"169.254.169.254","port":80}]}`)
		Expect(k8sClient.Create(ctx, endpoint)).Should(Succeed())
		availableTemplate("nc-app-blocked", nacosTemplateCUE("nacos-blocked"))
		reads, publishes := fake.readCount(), fake.publishCount()
		cfg := newConfig("nc-db-blocked", "nc-app-blocked", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("False/"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.GetCondition(configv1alpha1.ConditionNacosSynced).Message).Should(ContainSubstring("outbound policy refuses"))
		Expect(fake.readCount()).Should(Equal(reads), "no client was built, so nothing was read")
		Expect(fake.publishCount()).Should(Equal(publishes))
	})

	It("retries a failed publish with backoff and records each attempt on the condition", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-f"))).Should(Succeed())
		availableTemplate("nc-app-f", nacosTemplateCUE("nacos-f"))
		fake.setFailing(errors.New("nacos: 503"))
		cfg := newConfig("nc-db-f", "nc-app-f", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/PublishFailed"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseAvailable))
		Expect(got.Status.SecretRef).ShouldNot(BeNil())
		Expect(got.Status.GetCondition(configv1alpha1.ConditionNacosSynced).Message).Should(ContainSubstring("fail to publish the config to the nacos server"))
		Expect(got.Status.GetCondition(configv1alpha1.ConditionNacosSynced).Message).ShouldNot(ContainSubstring("nacos: 503"), "what the server answered stays in the controller log")
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(BeEmpty(), "no successful sync recorded yet")
		Expect(got.Status.ExpandedWriter.Nacos.Endpoint.Name).Should(Equal("nacos-f"), "the endpoint is recorded on a failed attempt too")
		By("the requeue keeps trying while Nacos keeps failing")
		Eventually(fake.publishCount, 15*time.Second, time.Second).Should(BeNumerically(">=", 2))

		By("Nacos recovers and the next retry publishes")
		fake.setFailing(nil)
		Eventually(nacosSynced(cfg), 60*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.lastPublish().Content).Should(Equal("mysqlHost = db\nmysqlPort = 3306\n"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(HaveLen(64))
	})

	It("records a publish Nacos refuses as PublishFailed and retries it, never as Published", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-f2"))).Should(Succeed())
		availableTemplate("nc-app-f2", nacosTemplateCUE("nacos-f2"))
		fake.setRefusing(true)
		cfg := newConfig("nc-db-f2", "nc-app-f2", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/PublishFailed"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseAvailable))
		Expect(got.Status.GetCondition(configv1alpha1.ConditionNacosSynced).Message).Should(ContainSubstring("fail to publish the config DEFAULT_GROUP/nc-db-f2: the nacos server refused it"))
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(BeEmpty(), "no successful sync recorded")
		By("the requeue keeps trying while Nacos keeps refusing")
		Eventually(fake.publishCount, 15*time.Second, time.Second).Should(BeNumerically(">=", 2))

		By("the server accepts and the next retry publishes")
		fake.setRefusing(false)
		Eventually(nacosSynced(cfg), 60*time.Second, time.Second).Should(Equal("True/Published"))
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(HaveLen(64))
	})

	It("never touches the client for a template without the block, and deleting a Config calls nothing", func() {
		availableTemplate("plain-g", testCUETemplate)
		cfg := &configv1alpha1.Config{
			ObjectMeta: metav1.ObjectMeta{Name: "plain-cfg-g", Namespace: ns},
			Spec: configv1alpha1.ConfigSpec{
				TemplateRef: &configv1alpha1.ConfigTemplateReference{Name: "plain-g", Namespace: ns},
				Properties:  rawExtension(map[string]string{"username": "alice"}),
			},
		}
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		var got configv1alpha1.Config
		eventuallyConfigPhase(ctx, client.ObjectKeyFromObject(cfg), configv1alpha1.ConfigPhaseAvailable, &got)
		Expect(got.Status.ExpandedWriter).Should(BeNil())
		for _, c := range got.Status.Conditions {
			Expect(c.Type).ShouldNot(Equal(configv1alpha1.ConditionNacosSynced), "no NacosSynced condition for a template without the block")
		}
		Expect(fake.calls()).Should(Equal(0))
		Expect(fake.clientsBuilt()).Should(Equal(0))

		By("deleting a nacos-backed Config removes nothing from Nacos")
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-g"))).Should(Succeed())
		availableTemplate("nc-app-g", nacosTemplateCUE("nacos-g"))
		nc := newConfig("nc-db-g", "nc-app-g", 3306)
		Expect(k8sClient.Create(ctx, nc)).Should(Succeed())
		Eventually(nacosSynced(nc), 15*time.Second, time.Second).Should(HavePrefix("True/"))
		calls := fake.calls()
		Expect(k8sClient.Delete(ctx, nc)).Should(Succeed())
		Eventually(func() bool {
			err := k8sClient.Get(ctx, client.ObjectKeyFromObject(nc), &got)
			return err != nil
		}, 15*time.Second, time.Second).Should(BeTrue())
		Consistently(fake.calls, 3*time.Second, time.Second).Should(Equal(calls))
		fake.mu.Lock()
		Expect(fake.store["DEFAULT_GROUP/nc-db-g"]).Should(Equal("mysqlHost = db\nmysqlPort = 3306\n"))
		fake.mu.Unlock()
	})

	It("re-syncs through the endpoint Secret watch when the endpoint config changes: read first, nothing published", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-i"))).Should(Succeed())
		availableTemplate("nc-app-i", nacosTemplateCUE("nacos-i"))
		cfg := newConfig("nc-db-i", "nc-app-i", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		endpointHash := got.Status.ExpandedWriter.Nacos.EndpointHash
		Expect(endpointHash).Should(HaveLen(64))
		contentHash := got.Status.ExpandedWriter.Nacos.ContentHash
		publishes := fake.publishCount()
		reads := fake.readCount()

		By("the endpoint points at another server: nothing but the Secret changes, the Config re-syncs")
		var endpoint corev1.Secret
		Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: "vela-system", Name: "nacos-i"}, &endpoint)).Should(Succeed())
		endpoint.Data[legacyconfig.SaveInputPropertiesKey] = []byte(`{"servers":[{"ipAddr":"10.0.0.2","port":8848}]}`)
		Expect(k8sClient.Update(ctx, &endpoint)).Should(Succeed())
		Eventually(func() string {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
			return got.Status.ExpandedWriter.Nacos.EndpointHash
		}, 15*time.Second, time.Second).ShouldNot(Equal(endpointHash))
		Expect(got.Status.ExpandedWriter.Nacos.ContentHash).Should(Equal(contentHash), "the content did not change")
		Expect(nacosSynced(cfg)()).Should(Equal("True/AlreadyCurrent"), "the other server (the same fake) already holds the content")
		Expect(fake.readCount()).Should(BeNumerically(">", reads))
		Expect(fake.publishCount()).Should(Equal(publishes))

		By("a reconcile with nothing changed is the fast path again")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		got.Annotations = map[string]string{"touch": "1"}
		Expect(k8sClient.Update(ctx, &got)).Should(Succeed())
		reads = fake.readCount()
		Consistently(fake.readCount, 3*time.Second, time.Second).Should(Equal(reads))
	})

	It("publishes to DEFAULT_GROUP for a template whose metadata has no group", func() {
		Expect(k8sClient.Create(ctx, legacyEndpoint("nacos-j"))).Should(Succeed())
		availableTemplate("nc-app-j", nacosTemplateWith("nacos-j", "dataId: parameter.dataId"))
		cfg := newConfig("nc-db-j", "nc-app-j", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())
		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(HavePrefix("True/"))
		Expect(fake.lastPublish().Group).Should(Equal("DEFAULT_GROUP"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(got.Status.Phase).Should(Equal(configv1alpha1.ConfigPhaseAvailable))
		Expect(got.Status.ExpandedWriter.Nacos.Group).Should(Equal("DEFAULT_GROUP"))
	})

	It("puts the Config in Error when the template's nacos block fails validation", func() {
		// no endpoint: the webhook would deny this template; with the webhooks off it
		// reaches the cluster and the reconciler must say what is wrong
		availableTemplate("nc-bad-h", `
template: {
	nacos: {
		format: "properties"
		metadata: {
			dataId: parameter.dataId
			group:  "DEFAULT_GROUP"
		}
		content: parameter.content
	}
	output: {
		apiVersion: "v1"
		kind:       "Secret"
	}
	parameter: {
		dataId: string
		content: {...}
	}
}
`)
		cfg := newConfig("nc-db-h", "nc-bad-h", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		var got configv1alpha1.Config
		eventuallyConfigError(ctx, client.ObjectKeyFromObject(cfg), "nacos.endpoint.name is required", &got)
		Expect(fake.calls()).Should(Equal(0))
	})

	It("refuses to sync when the endpoint Secret lacks the velacore-config label", func() {
		noLabelSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "nacos-no-catalog-label",
				Namespace: "vela-system",
			},
			Data: map[string][]byte{
				legacyconfig.SaveInputPropertiesKey: []byte(`{"servers":[{"ipAddr":"127.0.0.1","port":8848}]}`),
			},
		}
		Expect(k8sClient.Create(ctx, noLabelSecret)).Should(Succeed())

		availableTemplate("nc-app-no-catalog", nacosTemplateCUE("nacos"))
		cfg := newConfig("nc-db-no-catalog", "nc-app-no-catalog", 3306)
		Expect(k8sClient.Create(ctx, cfg)).Should(Succeed())

		Eventually(nacosSynced(cfg), 15*time.Second, time.Second).Should(Equal("False/EndpointUnreadable"))
		var got configv1alpha1.Config
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cfg), &got)).Should(Succeed())
		Expect(nacosMessage(&got)).Should(ContainSubstring("config.oam.dev/catalog"))
	})

})
