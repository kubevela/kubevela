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
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

func TestShowWebAddressDefaultsToLoopback(t *testing.T) {
	cmd := NewCapabilityShowCommand(common.Args{}, "", cmdutil.IOStreams{})
	f := cmd.Flags().Lookup("address")
	require.NotNil(t, f, "vela show needs an --address flag")
	require.Equal(t, "127.0.0.1", f.DefValue)
}

func TestReferenceDocsAddr(t *testing.T) {
	cases := []struct{ host, listen, browse string }{
		{"127.0.0.1", "127.0.0.1:18081", "127.0.0.1:18081"},
		{"", "127.0.0.1:18081", "127.0.0.1:18081"},
		{"localhost", "localhost:18081", "localhost:18081"},
		{"::1", "[::1]:18081", "[::1]:18081"},
		{"0.0.0.0", "0.0.0.0:18081", "127.0.0.1:18081"},
		{"::", "[::]:18081", "[::1]:18081"},
		{"[::1]", "[::1]:18081", "[::1]:18081"},
		{"[::]", "[::]:18081", "[::1]:18081"},
		{"192.168.1.10", "192.168.1.10:18081", "192.168.1.10:18081"},
	}
	for _, c := range cases {
		listen, browse := referenceDocsAddr(c.host)
		require.Equal(t, c.listen, listen, c.host)
		require.Equal(t, c.browse, browse, c.host)
	}
}

func TestLaunchReportsListenError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	errCh := make(chan error, 1)
	launch(&http.Server{Addr: l.Addr().String(), ReadHeaderTimeout: time.Second}, errCh)
	select {
	case err := <-errCh:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("a port that is already in use must be reported")
	}
}
