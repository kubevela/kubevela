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

package writer

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"github.com/stretchr/testify/require"

	nacosmock "github.com/oam-dev/kubevela/test/mock/nacos"
)

// TestNewClientChecksDestinations checks that a Nacos client is built only for destinations the
// controller's outbound policy allows. The endpoint config is a Secret whoever may write Secrets
// in the template's namespace writes, and the controller connects from its own network position.
func TestNewClientChecksDestinations(t *testing.T) {
	previous, previousLookup := NewNacosClient, lookupIPAddr
	t.Cleanup(func() { NewNacosClient, lookupIPAddr = previous, previousLookup })
	built := 0
	ctl := gomock.NewController(t)
	NewNacosClient = func(vo.NacosClientParam) (config_client.IConfigClient, error) {
		built++
		return nacosmock.NewMockIConfigClient(ctl), nil
	}
	lookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "metadata.internal.example":
			return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
		case "nacos.example":
			return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
		}
		return nil, errors.New("lookup " + host + " on 10.96.0.10:53: no such host")
	}
	data := &NacosData{NacosConfig: NacosConfig{Endpoint: ConfigRef{Name: "nacos", Namespace: "tenant"}}}
	servers := func(addr string) map[string]interface{} {
		return map[string]interface{}{EndpointServersKey: []interface{}{map[string]interface{}{"ipAddr": addr, "port": float64(8848)}}}
	}

	for name, endpoint := range map[string]map[string]interface{}{
		"a metadata address":                       servers("169.254.169.254"),
		"a link-local IPv6 address":                servers("fe80::1"),
		"a denied host name":                       servers("metadata.google.internal"),
		"a name that resolves to a denied address": servers("metadata.internal.example"),
		"an address server on a denied address":    {EndpointClientKey: map[string]interface{}{"endpoint": "169.254.169.254:8080"}},
	} {
		t.Run(name+" is refused before a client is built", func(t *testing.T) {
			r := require.New(t)
			built = 0
			_, _, err := data.NewClient(endpoint)
			r.ErrorContains(err, "blocked")
			r.NotContains(err.Error(), "169.254.169.254 ", "the resolved address goes to the log, not the status")
			r.Zero(built)
		})
	}

	t.Run("an allowed destination gets a client", func(t *testing.T) {
		r := require.New(t)
		built = 0
		_, _, err := data.NewClient(servers("nacos.example"))
		r.NoError(err)
		r.Equal(1, built)
	})

	t.Run("a name that does not resolve here is refused: the SDK could resolve it otherwise", func(t *testing.T) {
		r := require.New(t)
		built = 0
		_, _, err := data.NewClient(servers("unresolvable.example"))
		r.ErrorContains(err, "cannot resolve")
		r.NotContains(err.Error(), "10.96.0.10", "the resolver's answer goes to the log, not the status")
		r.Zero(built)
	})
}

// TestServerErrorSummary checks that what the Nacos SDK said is kept apart from what was
// attempted, so a status can show the one without the other.
func TestServerErrorSummary(t *testing.T) {
	r := require.New(t)
	ctl := gomock.NewController(t)
	mock := nacosmock.NewMockIConfigClient(ctl)
	mock.EXPECT().PublishConfig(gomock.Any()).Return(false, errors.New("dial tcp 10.0.0.9:8848: connect: connection refused"))
	data := &NacosData{NacosConfig: NacosConfig{
		Endpoint: ConfigRef{Name: "nacos", Namespace: "vela-system"},
		Format:   "properties",
		Metadata: NacosConfigMetadata{DataID: "nc-db", Group: "DEFAULT_GROUP"},
	}, Content: []byte("a = 1\n"), Client: mock}
	err := data.write(context.TODO(), nil)
	var serverErr *ServerError
	r.True(errors.As(err, &serverErr))
	r.NotContains(serverErr.Summary, "10.0.0.9")
	r.Contains(err.Error(), "connection refused", "the full error is still there for the CLI and the log")
}

// TestServerErrorRedactsCredentials checks that an SDK error quoting the endpoint's credentials
// does not carry them into Error, which the controller logs.
func TestServerErrorRedactsCredentials(t *testing.T) {
	r := require.New(t)
	previous := NewNacosClient
	t.Cleanup(func() { NewNacosClient = previous })
	NewNacosClient = func(vo.NacosClientParam) (config_client.IConfigClient, error) {
		return nil, errors.New("login failed with password=hunter2-marker secretKey=sk-marker")
	}
	data := &NacosData{NacosConfig: NacosConfig{Endpoint: ConfigRef{Name: "nacos", Namespace: "tenant"}}}
	_, _, err := data.NewClient(map[string]interface{}{
		EndpointServersKey: []interface{}{map[string]interface{}{"ipAddr": "203.0.113.10", "port": float64(8848)}},
		EndpointClientKey:  map[string]interface{}{"password": "hunter2-marker", "secretKey": "sk-marker"},
	})
	r.Error(err)
	r.NotContains(err.Error(), "hunter2-marker")
	r.NotContains(err.Error(), "sk-marker")
	r.Contains(err.Error(), "login failed")
}

// TestServerErrorMessage checks that a status keeps the SDK's static checks of the endpoint
// config, which hold no network detail, and nothing else it said.
func TestServerErrorMessage(t *testing.T) {
	static := &ServerError{Summary: "fail to build the nacos client for the endpoint ns/ep", Err: errors.New("server configs not found in properties"), sep: ": "}
	require.Equal(t, "fail to build the nacos client for the endpoint ns/ep: server configs not found in properties", static.Message())
	network := &ServerError{Summary: "fail to read the config from the nacos server", Err: errors.New("dial tcp 10.0.0.7:8848: connect: connection refused"), sep: ":"}
	require.Equal(t, "fail to read the config from the nacos server (the controller log has the details)", network.Message())
	require.NotContains(t, network.Message(), "10.0.0.7")
}
