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

package app

import (
	"context"
	"encoding/base64"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/auth/signature"
	velametrics "github.com/oam-dev/kubevela/pkg/monitor/metrics"
	"github.com/oam-dev/kubevela/pkg/oam"
)

var _ = Describe("The identity signature set up at start", func() {
	It("gives up a read of the published keys after a short time, as admission needs", func() {
		scheme := runtime.NewScheme()
		Expect(corev1.AddToScheme(scheme)).To(Succeed())
		// An API server that does not answer reads of the keys.
		stalled := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}).Build()
		keyring, err := signature.New(stalled, "vela-system", false)
		Expect(err).NotTo(HaveOccurred())
		// A well-formed signature that names a key this process has not loaded.
		claims := base64.RawURLEncoding.EncodeToString([]byte(`{"n":"name","t":1,"s":"x","d":"1"}`))
		meta := &metav1.ObjectMeta{Name: "example", Namespace: "team-a", Annotations: map[string]string{
			oam.AnnotationApplicationUsername:          "alice",
			oam.AnnotationApplicationIdentitySignature: "0123456789abcdef." + claims + ".AAAA",
		}}

		start := time.Now()
		Expect(verifier(keyring)(meta)).To(BeFalse())
		Expect(time.Since(start)).To(BeNumerically("<", 4*time.Second), "well inside the webhook's ten seconds")
	})

	It("reports the Applications whose identity would not be acted as to the metric", func() {
		const namespace = "identity-setup"
		cli, err := client.New(testConfig, client.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(client.IgnoreAlreadyExists(cli.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))).To(Succeed())
		mgr, err := ctrl.NewManager(testConfig, ctrl.Options{Metrics: metricsserver.Options{BindAddress: "0"}})
		Expect(err).NotTo(HaveOccurred())
		sign, verify := auth.SignIdentity, auth.VerifyIdentity
		DeferCleanup(func() { auth.SignIdentity, auth.VerifyIdentity = sign, verify })

		keyring, err := setupIdentitySignature(context.Background(), testConfig, mgr, namespace, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(auth.SignIdentity).NotTo(BeNil())
		Expect(keyring.ReportUnverified).NotTo(BeNil())
		keyring.ReportUnverified(7)
		Expect(testutil.ToFloat64(velametrics.ApplicationIdentityUnverified)).To(Equal(7.0))
	})
})
