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

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ocmclusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	joinTestNamespace = "vela-system"
	joinTestCluster   = "victim"
	joinTestApp       = "topology-app"
	oldEndpoint       = "https://endpoint-a:6443"
	newEndpoint       = "https://endpoint-b:6443"
)

func newJoinTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(s))
	require.NoError(t, v1beta1.AddToScheme(s))
	require.NoError(t, ocmclusterv1.AddToScheme(s))
	return s
}

// joinTestClusterSecret builds a cluster secret as it exists for an already joined cluster
func joinTestClusterSecret(clusterName string, endpoint string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      clusterName,
			Namespace: joinTestNamespace,
			Labels:    map[string]string{clustercommon.LabelKeyClusterCredentialType: "ServiceAccountToken"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"endpoint": []byte(endpoint),
			"token":    []byte("original-token"),
		},
	}
}

// joinTestTopologyApp builds an application whose topology policy selects clusters by
// label, which `vela cluster join` bumps the publish version of after a join.
func joinTestTopologyApp() *v1beta1.Application {
	return &v1beta1.Application{
		ObjectMeta: metav1.ObjectMeta{Name: joinTestApp, Namespace: "default"},
		Spec: v1beta1.ApplicationSpec{
			Policies: []v1beta1.AppPolicy{{
				Name:       "topology",
				Type:       "topology",
				Properties: &runtime.RawExtension{Raw: []byte(`{"clusterLabelSelector":{"project":"kubevela"}}`)},
			}},
		},
	}
}

// writeJoinTestKubeConfig writes a kubeconfig pointing at the given endpoint and returns its path
func writeJoinTestKubeConfig(t *testing.T, clusterName string, endpoint string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "child.kubeconfig")
	content := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: ctx
clusters:
- name: %s
  cluster:
    server: %s
    insecure-skip-tls-verify: true
contexts:
- name: ctx
  context:
    cluster: %s
    user: child-user
users:
- name: child-user
  user:
    token: new-token
`, clusterName, endpoint, clusterName)
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	return path
}

// newFakeAPIServer serves the minimum a controller-runtime client needs to read a cluster
// secret that already carries cluster version info, so that joining does not reach out to
// a real control plane for the version of the joined cluster. Only SetClusterVersionInfo
// talks to it, so the returned counter tells whether that step ran.
func newFakeAPIServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	version, err := json.Marshal(velatypes.ControlPlaneClusterVersion)
	require.NoError(t, err)
	requests := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"],"serverAddressByClientCIDRs":[]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		case r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"secrets","singularName":"","namespaced":true,"kind":"Secret","verbs":["get","update"]}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/"+joinTestNamespace+"/secrets/"):
			name := filepath.Base(r.URL.Path)
			secret := joinTestClusterSecret(name, "https://whatever:6443")
			secret.APIVersion, secret.Kind = "v1", "Secret"
			secret.Annotations = map[string]string{velatypes.AnnotationClusterVersion: string(version)}
			bs, err := json.Marshal(secret)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(bs)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","code":404}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, requests
}

// runClusterJoin executes the cluster join command with stdin holding the given input,
// returning everything the command printed.
func runClusterJoin(t *testing.T, cli client.Client, host string, stdinContent string, args ...string) (string, error) {
	t.Helper()

	oldNS := multicluster.ClusterGatewaySecretNamespace
	multicluster.ClusterGatewaySecretNamespace = joinTestNamespace
	t.Cleanup(func() { multicluster.ClusterGatewaySecretNamespace = oldNS })

	stdinPath := filepath.Join(t.TempDir(), "stdin")
	require.NoError(t, os.WriteFile(stdinPath, []byte(stdinContent), 0600))
	stdin, err := os.Open(filepath.Clean(stdinPath))
	require.NoError(t, err)
	oldStdin := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = stdin.Close()
	})

	c := common.Args{Schema: cli.Scheme()}
	c.SetClient(cli)
	require.NoError(t, c.SetConfig(&rest.Config{Host: host}))

	out := &bytes.Buffer{}
	cmd := NewClusterJoinCommand(&c, cmdutil.IOStreams{In: stdin, Out: out, ErrOut: out})
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err = cmd.Execute()
	return out.String(), err
}

func newJoinTestClient(t *testing.T) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(newJoinTestScheme(t)).
		WithObjects(joinTestClusterSecret(joinTestCluster, oldEndpoint), joinTestTopologyApp()).Build()
}

func getJoinTestSecret(t *testing.T, cli client.Client) *corev1.Secret {
	t.Helper()
	secret := &corev1.Secret{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Name: joinTestCluster, Namespace: joinTestNamespace}, secret))
	return secret
}

func getJoinTestAppPublishVersion(t *testing.T, cli client.Client) string {
	t.Helper()
	app := &v1beta1.Application{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Name: joinTestApp, Namespace: "default"}, app))
	return oam.GetPublishVersion(app)
}

func TestClusterJoinOverwriteDeclined(t *testing.T) {
	testCases := map[string]string{
		"answer n":                 "n\n",
		"answer n without newline": "n",
		"empty stdin":              "",
		"unrecognised answer":      "maybe\n",
	}
	for name, stdinContent := range testCases {
		t.Run(name, func(t *testing.T) {
			cli := newJoinTestClient(t)
			kubeConfigPath := writeJoinTestKubeConfig(t, joinTestCluster, newEndpoint)
			srv, requests := newFakeAPIServer(t)

			out, err := runClusterJoin(t, cli, srv.URL, stdinContent,
				kubeConfigPath, "--name", joinTestCluster, "--labels", "project=kubevela")
			require.EqualError(t, err, "cancelled, cluster victim was not changed")
			require.NotContains(t, out, "Successfully")

			secret := getJoinTestSecret(t, cli)
			require.Equal(t, []byte(oldEndpoint), secret.Data["endpoint"], "endpoint must not be overwritten")
			require.Equal(t, []byte("original-token"), secret.Data["token"], "token must not be overwritten")
			require.NotContains(t, secret.Labels, "project", "--labels must not be applied")
			require.Empty(t, getJoinTestAppPublishVersion(t, cli), "topology policy apps must not be updated")
			require.Zero(t, requests.Load(), "cluster version info must not be set")
		})
	}
}

func TestClusterJoinOverwriteAccepted(t *testing.T) {
	testCases := map[string]struct {
		stdinContent string
		assumeYes    bool
	}{
		"answer y":                 {stdinContent: "y\n"},
		"answer yes":               {stdinContent: "yes\n"},
		"answer y without newline": {stdinContent: "y"},
		"--yes flag":               {assumeYes: true},
	}
	for name, tc := range testCases {
		t.Run(name, func(t *testing.T) {
			oldAssumeYes := assumeYes
			assumeYes = tc.assumeYes
			t.Cleanup(func() { assumeYes = oldAssumeYes })

			cli := newJoinTestClient(t)
			kubeConfigPath := writeJoinTestKubeConfig(t, joinTestCluster, newEndpoint)
			srv, requests := newFakeAPIServer(t)

			out, err := runClusterJoin(t, cli, srv.URL, tc.stdinContent,
				kubeConfigPath, "--name", joinTestCluster, "--labels", "project=kubevela")
			require.NoError(t, err)
			require.Contains(t, out, "Successfully add cluster victim, endpoint: https://endpoint-b:6443.")

			secret := getJoinTestSecret(t, cli)
			require.Equal(t, []byte(newEndpoint), secret.Data["endpoint"])
			require.Equal(t, []byte("new-token"), secret.Data["token"])
			require.Equal(t, "kubevela", secret.Labels["project"])
			require.NotEmpty(t, getJoinTestAppPublishVersion(t, cli))
			require.NotZero(t, requests.Load())
		})
	}
}

func TestClusterJoinFreshCluster(t *testing.T) {
	cli := fake.NewClientBuilder().WithScheme(newJoinTestScheme(t)).Build()
	kubeConfigPath := writeJoinTestKubeConfig(t, "brand-new", "https://endpoint-c:6443")
	srv, _ := newFakeAPIServer(t)

	out, err := runClusterJoin(t, cli, srv.URL, "", kubeConfigPath, "--name", "brand-new")
	require.NoError(t, err)
	require.Contains(t, out, "Successfully add cluster brand-new, endpoint: https://endpoint-c:6443.")
	require.NotContains(t, out, "already exists")

	var secret corev1.Secret
	require.NoError(t, cli.Get(context.Background(), client.ObjectKey{Name: "brand-new", Namespace: joinTestNamespace}, &secret))
	require.Equal(t, []byte("https://endpoint-c:6443"), secret.Data["endpoint"])
}
