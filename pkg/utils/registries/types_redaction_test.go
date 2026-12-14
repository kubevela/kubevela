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

package registries

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCredentialsFormatRedacted(t *testing.T) {
	const password = "pa55w0rd-marker"
	reg := &ImageRegistry{Registry: "r.example", Auth: Auth{Username: "u", Password: password}}
	entry := DockerConfigEntry{Username: "u", Password: password, Auth: "dTpwYTU1dzByZC1tYXJrZXI="}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		require.NotContains(t, fmt.Sprintf(format, reg), password, format)
		require.NotContains(t, fmt.Sprintf(format, *reg), password, format)
		require.NotContains(t, fmt.Sprintf(format, entry), password, format)
		require.NotContains(t, fmt.Sprintf(format, entry), entry.Auth, format)
	}
	require.Contains(t, fmt.Sprintf("%v", reg), "r.example")
}
