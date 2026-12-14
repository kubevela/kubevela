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

package cli

import (
	"fmt"
	"os"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/fatih/color"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
)

func TestParseMap(t *testing.T) {
	testcase := []struct {
		args     []string
		res      map[string]interface{}
		nilError bool
	}{
		{
			args: []string{"key1=value1"},
			res: map[string]interface{}{
				"key1": "value1",
			},
			nilError: true,
		},
		{
			args: []string{"dbUrl=mongodb=mgset-58800212"},
			res: map[string]interface{}{
				"dbUrl": "mongodb=mgset-58800212",
			},
			nilError: true,
		},
		{
			args: []string{"imagePullSecrets={a,b,c}"},
			res: map[string]interface{}{
				"imagePullSecrets": []interface{}{
					"a", "b", "c",
				},
			},
			nilError: true,
		},
		{
			args: []string{"image.repo=www.test.com", "image.tag=1.1"},
			res: map[string]interface{}{
				"image": map[string]interface{}{
					"repo": "www.test.com",
					"tag":  "1.1",
				},
			},
			nilError: true,
		},
		{
			args: []string{"local=true"},
			res: map[string]interface{}{
				"local": true,
			},
			nilError: true,
		},
		{
			args: []string{"replicas=3"},
			res: map[string]interface{}{
				"replicas": int64(3),
			},
			nilError: true,
		},
	}
	for _, s := range testcase {
		r, err := parseAddonArgsToMap(s.args)
		if s.nilError {
			assert.NoError(t, err)
			assert.Equal(t, s.res, r)
		} else {
			assert.Error(t, err, fmt.Sprintf("%v should be error case", s.args))
		}
	}
}

func TestAddonEnableCmdWithErrLocalPath(t *testing.T) {
	testcase := []struct {
		args   []string
		errMsg string
	}{
		{
			args:   []string{"./a_local_path"},
			errMsg: "addon directory ./a_local_path not found in local",
		},
		{
			args:   []string{"a_local_path/"},
			errMsg: "addon directory a_local_path/ not found in local",
		},
	}

	ioStream := util.IOStreams{}
	commandArgs := common.Args{}
	cmd := NewAddonEnableCommand(commandArgs, ioStream)
	initCommand(cmd)

	for _, s := range testcase {
		cmd.SetArgs(s.args)
		err := cmd.Execute()
		assert.Error(t, err, s.errMsg)
	}
}

var _ = Describe("Test AddonRegistry Cmd", func() {
	It("Test AddonRegistryAddCmd", func() {
		testAddonRegistryAddCmd()
	})
})

func testAddonRegistryAddCmd() {
	testcase := []struct {
		args   []string
		errMsg string
		result *pkgaddon.Registry
	}{
		{
			args:   []string{"noAuthRegistry", "--type=helm", "--endpoint=http://127.0.0.1/chartrepo/oam"},
			errMsg: "fail to add no auth addon registry",
		},
		{
			args:   []string{"basicAuthRegistry", "--type=helm", "--endpoint=http://127.0.0.1/chartrepo/oam", "--username=hello", "--password=word"},
			errMsg: "fail to add basis auth addon registry",
		},
		{
			args: []string{"skipTlsRegistry", "--type=helm", "--endpoint=https://127.0.0.1/chartrepo/oam", "--insecureSkipTLS=true"},
		},
	}

	ioStream := util.IOStreams{}
	commandArgs := common.Args{}
	commandArgs.SetClient(k8sClient)

	cmd := NewAddAddonRegistryCommand(commandArgs, ioStream)

	for _, s := range testcase {
		cmd.SetArgs(s.args)
		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
	}
}

func TestAddonUpgradeCmdWithErrLocalPath(t *testing.T) {
	testcase := []struct {
		args   []string
		errMsg string
	}{
		{
			args:   []string{"./a_local_path"},
			errMsg: "addon directory ./a_local_path not found in local",
		},
		{
			args:   []string{"a_local_path/"},
			errMsg: "addon directory a_local_path/ not found in local",
		},
	}

	ioStream := util.IOStreams{}
	commandArgs := common.Args{}
	cmd := NewAddonUpgradeCommand(commandArgs, ioStream)
	initCommand(cmd)

	for _, s := range testcase {
		cmd.SetArgs(s.args)
		err := cmd.Execute()
		assert.Error(t, err, s.errMsg)
	}
}

func TestTransCluster(t *testing.T) {
	testcase := []struct {
		str string
		res []interface{}
	}{
		{
			str: "{cluster1, cluster2}",
			res: []interface{}{"cluster1", "cluster2"},
		},
		{
			str: "{cluster1,cluster2}",
			res: []interface{}{"cluster1", "cluster2"},
		},
		{
			str: "{cluster1,  cluster2   }",
			res: []interface{}{"cluster1", "cluster2"},
		},
	}
	for _, s := range testcase {
		assert.Equal(t, transClusters(s.str), s.res)
	}
}

func TestGenerateAvailableVersions(t *testing.T) {
	type testcase struct {
		inVersion string
		versions  []string
	}
	testcases := []struct {
		c   testcase
		res string
	}{
		{
			c: testcase{
				inVersion: "1.2.1",
				versions:  []string{"1.2.1"},
			},
			res: fmt.Sprintf("[%s]", color.New(color.Bold, color.FgGreen).Sprintf("1.2.1")),
		},
		{
			c: testcase{
				inVersion: "1.2.1",
				versions:  []string{"1.2.3", "1.2.2", "1.2.1"},
			},
			res: fmt.Sprintf("[%s, 1.2.3, 1.2.2]", color.New(color.Bold, color.FgGreen).Sprintf("1.2.1")),
		},
		{
			c: testcase{
				inVersion: "1.2.1",
				versions:  []string{"1.2.3", "1.2.2", "1.2.1", "1.2.0"},
			},
			res: fmt.Sprintf("[%s, 1.2.3, 1.2.2, ...]", color.New(color.Bold, color.FgGreen).Sprintf("1.2.1")),
		},
	}
	for _, s := range testcases {
		re := genAvailableVersionInfo(s.c.versions, s.c.inVersion, 3)
		assert.Equal(t, re, s.res)
	}
}

func TestLimitStringLength(t *testing.T) {
	type testcase struct {
		testString  string
		lengthLimit int
	}

	testcases := []struct {
		c   testcase
		res string
	}{
		// len = limit
		{
			c: testcase{
				testString:  "4444",
				lengthLimit: 4,
			},
			res: "4444",
		},
		// len > limit
		{
			c: testcase{
				testString:  "3333",
				lengthLimit: 3,
			},
			res: "333...",
		},
		// len < limit
		{
			c: testcase{
				testString:  "22",
				lengthLimit: 3,
			},
			res: "22",
		},
		// limit = 0
		{
			c: testcase{
				testString:  "000",
				lengthLimit: 0,
			},
			res: "000",
		},
		// limit < 0
		{
			c: testcase{
				testString:  "000",
				lengthLimit: -1,
			},
			res: "000",
		},
	}

	for _, s := range testcases {
		re := limitStringLength(s.c.testString, s.c.lengthLimit)
		assert.Equal(t, re, s.res)
	}
}

func TestAddonPackageCmdWithInvalidArgs(t *testing.T) {
	testcase := []struct {
		args []string
		msg  string
	}{
		{
			args: []string{},
			msg:  "must specify addon directory path",
		},
		{
			args: []string{"./a_local_path"},
			msg:  "fail to package",
		},
		{
			args: []string{"a_local_path/"},
			msg:  "fail to package",
		},
	}

	commandArgs := common.Args{}
	cmd := NewAddonPackageCommand(commandArgs)

	for _, s := range testcase {
		cmd.SetArgs(s.args)
		err := cmd.Execute()
		assert.ErrorContains(t, err, s.msg)
	}
}

func TestPackageValidAddon(t *testing.T) {
	commandArgs := common.Args{}
	cmd := NewAddonPackageCommand(commandArgs)
	cmd.SetArgs([]string{"./test-data/addon/sample"})
	err := cmd.Execute()
	assert.NoError(t, err)
	defer func() {
		_ = os.RemoveAll("sample-1.0.1.tgz")
	}()
}

func TestGenerateParameterString(t *testing.T) {
	testcase := []struct {
		status       pkgaddon.Status
		addonPackage *pkgaddon.WholeAddonPackage
		outputs      []string
	}{
		{
			status: pkgaddon.Status{},
			addonPackage: &pkgaddon.WholeAddonPackage{
				APISchema: nil,
			},
			outputs: []string{""},
		},
		{
			status: pkgaddon.Status{
				Parameters: map[string]interface{}{
					"database": "kubevela",
					"dbType":   "kubeapi",
				},
			},
			addonPackage: &pkgaddon.WholeAddonPackage{
				APISchema: &openapi3.Schema{
					Required: []string{"dbType", "serviceAccountName", "serviceType", "dex"},
					Properties: openapi3.Schemas{
						"database": &openapi3.SchemaRef{
							Value: &openapi3.Schema{
								Description: "Specify the database name, for the kubeapi db type, it represents namespace.",
								Default:     nil,
							},
						},
						"dbURL": &openapi3.SchemaRef{
							Value: &openapi3.Schema{
								Description: "Specify the MongoDB URL. it only enabled where DB type is MongoDB.",
								Default:     "abc.com",
							},
						},
						"dbType": &openapi3.SchemaRef{
							Value: &openapi3.Schema{
								Description: "Specify the database type, current support KubeAPI(default) and MongoDB.",
								Enum:        []interface{}{"kubeapi", "mongodb"},
							},
						},
					},
				},
			},
			outputs: []string{
				// dbType
				color.New(color.FgCyan).Sprintf("-> ") +
					color.New(color.Bold).Sprint("dbType") + ": " +
					"Specify the database type, current support KubeAPI(default) and MongoDB.\n" +
					"\tcurrent value: " + color.New(color.FgGreen).Sprint("\"kubeapi\"\n") +
					"\trequired: " + color.GreenString("✔\n") +
					"\toptions: \"kubeapi\", \"mongodb\"\n",
				// dbURL
				color.New(color.FgCyan).Sprintf("-> ") +
					color.New(color.Bold).Sprint("dbURL") + ": " +
					"Specify the MongoDB URL. it only enabled where DB type is MongoDB.\n" +
					"\tdefault: " + "\"abc.com\"\n",
				// database
				color.New(color.FgCyan).Sprintf("-> ") +
					color.New(color.Bold).Sprint("database") + ": " +
					"Specify the database name, for the kubeapi db type, it represents namespace.\n" +
					"\tcurrent value: " + color.New(color.FgGreen).Sprint("\"kubevela\""),
			},
		},
	}

	for _, s := range testcase {
		res := generateParameterString(s.status, s.addonPackage)
		for _, o := range s.outputs {
			assert.Contains(t, res, o)
		}

	}
}

func TestNewAddonCreateCommand(t *testing.T) {
	cmd := NewAddonInitCommand()
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	assert.ErrorContains(t, err, "required")

	cmd.SetArgs([]string{"--chart", "a", "--helm-repo", "https://some.com", "--chart-version", "c"})
	err = cmd.Execute()
	assert.ErrorContains(t, err, "required")

	cmd.SetArgs([]string{"test-addon", "--chart", "a", "--helm-repo", "https://some.com", "--chart-version", "c"})
	err = cmd.Execute()
	assert.NoError(t, err)
	_ = os.RemoveAll("test-addon")

	cmd.SetArgs([]string{"test-addon"})
	err = cmd.Execute()
	assert.NoError(t, err)
	_ = os.RemoveAll("test-addon")

}

func TestCheckSpecifyRegistry(t *testing.T) {
	testCases := []struct {
		name      string
		registry  string
		addonName string
		hasError  bool
	}{
		{
			name:      "fluxcd",
			registry:  "",
			addonName: "fluxcd",
			hasError:  false,
		},
		{
			name:      "kubevela/fluxcd",
			registry:  "kubevela",
			addonName: "fluxcd",
			hasError:  false,
		},
		{
			name:      "test/kubevela/fluxcd",
			registry:  "",
			addonName: "",
			hasError:  true,
		},
	}
	for _, testCase := range testCases {
		r, n, err := splitSpecifyRegistry(testCase.name)
		assert.Equal(t, err != nil, testCase.hasError)
		assert.Equal(t, r, testCase.registry)
		assert.Equal(t, n, testCase.addonName)
	}
}

func TestSetPushPasswordFromStdin(t *testing.T) {
	newCommand := func(input string) *cobra.Command {
		cmd := &cobra.Command{}
		cmd.Flags().String("password", "", "")
		cmd.SetIn(strings.NewReader(input))
		return cmd
	}

	t.Run("reads password and removes only line endings", func(t *testing.T) {
		cmd := newCommand(" secret with spaces \r\n")
		pushCmd := &pkgaddon.PushCmd{PasswordStdin: true}

		err := setPushPasswordFromStdin(cmd, pushCmd)

		assert.NoError(t, err)
		assert.Equal(t, " secret with spaces ", pushCmd.Password)
	})

	t.Run("stdin overrides an environment-derived password", func(t *testing.T) {
		cmd := newCommand("stdin-password\n")
		pushCmd := &pkgaddon.PushCmd{
			PasswordStdin: true,
			Password:      "environment-password",
		}

		err := setPushPasswordFromStdin(cmd, pushCmd)

		assert.NoError(t, err)
		assert.Equal(t, "stdin-password", pushCmd.Password)
	})

	t.Run("rejects password flag with password stdin", func(t *testing.T) {
		cmd := newCommand("stdin-password\n")
		assert.NoError(t, cmd.Flags().Set("password", "flag-password"))
		pushCmd := &pkgaddon.PushCmd{PasswordStdin: true}

		err := setPushPasswordFromStdin(cmd, pushCmd)

		assert.ErrorContains(t, err, "cannot be used together")
	})

	t.Run("rejects an empty stdin password", func(t *testing.T) {
		cmd := newCommand("\r\n")
		pushCmd := &pkgaddon.PushCmd{PasswordStdin: true}

		err := setPushPasswordFromStdin(cmd, pushCmd)

		assert.ErrorContains(t, err, "is empty")
	})

	t.Run("does not consume stdin when disabled", func(t *testing.T) {
		cmd := newCommand("unused")
		pushCmd := &pkgaddon.PushCmd{Password: "existing"}

		err := setPushPasswordFromStdin(cmd, pushCmd)

		assert.NoError(t, err)
		assert.Equal(t, "existing", pushCmd.Password)
	})
}

func TestSetRegistryPasswordFromStdin(t *testing.T) {
	newCommand := func(input string) *cobra.Command {
		cmd := &cobra.Command{}
		parseArgsFromFlag(cmd)
		cmd.SetIn(strings.NewReader(input))
		assert.NoError(t, cmd.Flags().Set(addonPasswordStdin, "true"))
		assert.NoError(t, cmd.Flags().Set(addonRegistryType, addonOCIType))
		return cmd
	}

	t.Run("sets the shared password flag", func(t *testing.T) {
		cmd := newCommand("registry-password\n")

		err := setRegistryPasswordFromStdin(cmd)

		assert.NoError(t, err)
		password, getErr := cmd.Flags().GetString(addonPassword)
		assert.NoError(t, getErr)
		assert.Equal(t, "registry-password", password)
	})

	t.Run("rejects password flag with password stdin", func(t *testing.T) {
		cmd := newCommand("stdin-password\n")
		assert.NoError(t, cmd.Flags().Set(addonPassword, "flag-password"))

		err := setRegistryPasswordFromStdin(cmd)

		assert.ErrorContains(t, err, "cannot be used together")
	})

	t.Run("rejects empty input", func(t *testing.T) {
		cmd := newCommand("\n")

		err := setRegistryPasswordFromStdin(cmd)

		assert.ErrorContains(t, err, "is empty")
	})

	// Only helm and oci records have a password field. For any other type the
	// flag would consume the piped secret and discard it, leaving an
	// unauthenticated registry and no explanation.
	t.Run("rejects a registry type that has no password", func(t *testing.T) {
		for _, registryType := range []string{addonGitType, addonGitlabType, addonGiteeType, addonOssType} {
			cmd := newCommand("registry-password\n")
			assert.NoError(t, cmd.Flags().Set(addonRegistryType, registryType))

			err := setRegistryPasswordFromStdin(cmd)

			assert.ErrorContains(t, err, "--password-stdin is only supported for")
			password, getErr := cmd.Flags().GetString(addonPassword)
			assert.NoError(t, getErr)
			assert.Empty(t, password, "the piped password must not be consumed for %s", registryType)

			// git/gitee/gitlab authenticate with --gitToken, so the error may
			// point there. OSS has no credential flag at all: telling its user
			// to use --gitToken would send them chasing a flag getRegistryFromArgs
			// never reads for that type.
			if registryType == addonOssType {
				assert.NotContains(t, err.Error(), addonGitToken, "an OSS registry has no --gitToken to suggest")
			}
		}
	})
}

// TestNewUpdateAddonRegistryCommandWiresIOStreamsIn is the same contract for
// the update command, which discarded its IOStreams entirely and so read
// --password-stdin from the process's os.Stdin.
func TestNewUpdateAddonRegistryCommandWiresIOStreamsIn(t *testing.T) {
	ioStream := util.IOStreams{In: strings.NewReader("updated-password\n")}
	cmd := NewUpdateAddonRegistryCommand(common.Args{}, ioStream)
	assert.NoError(t, cmd.Flags().Set(addonPasswordStdin, "true"))
	assert.NoError(t, cmd.Flags().Set(addonRegistryType, addonOCIType))

	err := setRegistryPasswordFromStdin(cmd)
	assert.NoError(t, err)
	password, err := cmd.Flags().GetString(addonPassword)
	assert.NoError(t, err)
	assert.Equal(t, "updated-password", password)
}

// TestNewAddonPushCommandWiresIOStreamsIn is the same contract for `vela addon
// push --password-stdin`, which read the process's os.Stdin rather than the
// IOStreams the command was constructed with.
func TestNewAddonPushCommandWiresIOStreamsIn(t *testing.T) {
	ioStream := util.IOStreams{In: strings.NewReader("pushed-password\n")}
	cmd := NewAddonPushCommand(common.Args{}, ioStream)
	pushCmd := &pkgaddon.PushCmd{PasswordStdin: true}

	err := setPushPasswordFromStdin(cmd, pushCmd)

	assert.NoError(t, err)
	assert.Equal(t, "pushed-password", pushCmd.Password)
}

func TestGetRegistryFromArgsOCIWritesHelmBlock(t *testing.T) {
	parse := func(flags ...string) (*pkgaddon.Registry, error) {
		cmd := &cobra.Command{}
		parseArgsFromFlag(cmd)
		if err := cmd.Flags().Parse(flags); err != nil {
			return nil, err
		}
		return getRegistryFromArgs(cmd, []string{"private"})
	}

	t.Run("--type oci writes a Helm block with a token", func(t *testing.T) {
		registry, err := parse(
			"--type=oci",
			"--endpoint=oci://registry.example.com/addons",
			"--username=robot",
			"--password=secret",
		)
		require.NoError(t, err)
		require.NotNil(t, registry.Helm)
		assert.Equal(t, "oci://registry.example.com/addons", registry.Helm.URL)
		assert.Equal(t, "secret", registry.Helm.Token)
		assert.Empty(t, registry.Helm.Password, "an oci registry must not carry a ConfigMap password")
	})

	t.Run("--type helm with an oci endpoint produces the same record", func(t *testing.T) {
		viaOCI, err := parse("--type=oci", "--endpoint=oci://registry.example.com/addons",
			"--username=robot", "--password=secret")
		require.NoError(t, err)
		viaHelm, err := parse("--type=helm", "--endpoint=oci://registry.example.com/addons",
			"--username=robot", "--password=secret")
		require.NoError(t, err)
		assert.Equal(t, viaOCI.Helm, viaHelm.Helm)
	})

	t.Run("--type helm with an https endpoint keeps using password", func(t *testing.T) {
		registry, err := parse("--type=helm", "--endpoint=https://charts.example.com",
			"--username=u", "--password=pw")
		require.NoError(t, err)
		assert.Equal(t, "pw", registry.Helm.Password)
		assert.Empty(t, registry.Helm.Token, "an http repository must not carry a secret-backed token")
	})

	t.Run("--type oci rejects a non-oci endpoint", func(t *testing.T) {
		_, err := parse("--type=oci", "--endpoint=https://registry.example.com/addons")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "oci://")
	})

	t.Run("credentials must be supplied together", func(t *testing.T) {
		_, err := parse("--type=helm", "--endpoint=oci://registry.example.com/addons", "--password=secret")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "supplied together")
	})
}

func TestInjectSchedulingArgs(t *testing.T) {
	t.Cleanup(func() {
		addonNodeSelector = nil
		addonSchedulingFile = ""
	})

	t.Run("nodeSelector merges and clears package flags", func(t *testing.T) {
		addonNodeSelector = map[string]string{"disktype": "ssd"}
		addonSchedulingFile = ""
		args := map[string]interface{}{}
		require.NoError(t, injectSchedulingArgs(args))
		require.Empty(t, addonNodeSelector)
		require.Empty(t, addonSchedulingFile)

		props, err := pkgaddon.ExtractSchedulingFromArgs(args)
		require.NoError(t, err)
		require.Equal(t, "ssd", props.NodeSelector["disktype"])
	})

	t.Run("scheduling-file loads affinity and clears path", func(t *testing.T) {
		f, err := os.CreateTemp(t.TempDir(), "sched-*.yaml")
		require.NoError(t, err)
		_, err = f.WriteString("nodeSelector:\n  node-type: infra\naffinity:\n  nodeAffinity:\n    requiredDuringSchedulingIgnoredDuringExecution:\n      nodeSelectorTerms: []\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())

		addonNodeSelector = nil
		addonSchedulingFile = f.Name()
		args := map[string]interface{}{}
		require.NoError(t, injectSchedulingArgs(args))
		require.Empty(t, addonSchedulingFile)

		props, err := pkgaddon.ExtractSchedulingFromArgs(args)
		require.NoError(t, err)
		require.Equal(t, "infra", props.NodeSelector["node-type"])
		require.NotNil(t, props.Affinity)
	})

	t.Run("nodeSelector overlays file values", func(t *testing.T) {
		f, err := os.CreateTemp(t.TempDir(), "sched-*.yaml")
		require.NoError(t, err)
		_, err = f.WriteString("nodeSelector:\n  disktype: hdd\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())

		addonSchedulingFile = f.Name()
		addonNodeSelector = map[string]string{"disktype": "ssd", "zone": "a"}
		args := map[string]interface{}{}
		require.NoError(t, injectSchedulingArgs(args))

		props, err := pkgaddon.ExtractSchedulingFromArgs(args)
		require.NoError(t, err)
		require.Equal(t, "ssd", props.NodeSelector["disktype"])
		require.Equal(t, "a", props.NodeSelector["zone"])
	})

	t.Run("empty flags leave args untouched", func(t *testing.T) {
		addonNodeSelector = nil
		addonSchedulingFile = ""
		args := map[string]interface{}{"replicas": 1}
		require.NoError(t, injectSchedulingArgs(args))
		_, ok := args[pkgaddon.SchedulingArg]
		require.False(t, ok)
		require.Equal(t, 1, args["replicas"])
	})
}

func TestFormatDeprecatedDefinitions(t *testing.T) {
	assert.Empty(t, formatDeprecatedDefinitions(nil))
	got := formatDeprecatedDefinitions([]pkgaddon.DeprecatedDefinition{
		{DefinitionRef: pkgaddon.DefinitionRef{Kind: "ComponentDefinition", Name: "xbucket-v1"}, By: "addon:crossplane@2.0.0",
			UsedBy: []k8stypes.NamespacedName{{Namespace: "team-a", Name: "shop"}, {Namespace: "team-b", Name: "tea"}}},
		{DefinitionRef: pkgaddon.DefinitionRef{Kind: "TraitDefinition", Name: "metrics-v1"}, By: "addon:crossplane@2.0.0"},
	})
	assert.Contains(t, got, "Deprecated definitions")
	assert.Contains(t, got, "  ComponentDefinition xbucket-v1: left out by addon crossplane@2.0.0, used by team-a/shop, team-b/tea\n")
	assert.Contains(t, got, "  TraitDefinition metrics-v1: left out by addon crossplane@2.0.0, unused\n")
}

func TestFormatDeprecatedDefinitionsNamesCrateDefinitionsAsApplicationsWriteThem(t *testing.T) {
	got := formatDeprecatedDefinitions([]pkgaddon.DeprecatedDefinition{
		{DefinitionRef: pkgaddon.DefinitionRef{Kind: "ComponentDefinition", Name: "aws-s3-v1-bucket"}, Type: "aws-s3/v1/bucket", By: "addon:storage@2.0.0",
			UsedBy: []k8stypes.NamespacedName{{Namespace: "team-a", Name: "shop"}}},
	})
	assert.Equal(t, "Deprecated crate definitions (kept while in use; the next upgrade removes them once unused):\n"+
		"  ComponentDefinition aws-s3/v1/bucket: left out by addon storage@2.0.0, used by team-a/shop\n", got)
	assert.NotContains(t, got, "Deprecated definitions")
}

func TestDescribeRenderTrigger(t *testing.T) {
	platform := &pkgaddon.ApplicationRef{Namespace: "default", Name: "platform"}
	for trigger, want := range map[pkgaddon.RenderTrigger]string{
		{Kind: pkgaddon.TriggerAddonUpgrade}:                              "the next `vela addon upgrade kit`",
		{Kind: pkgaddon.TriggerAddonEnableChangedParameters}:              "the next `vela addon enable kit` with changed parameters",
		{Kind: pkgaddon.TriggerComponentChange, Application: platform}:    "the next change to the addon component of Application default/platform, such as a version upgrade or a parameter change",
		{Kind: pkgaddon.TriggerApplicationRestart, Application: platform}: "a restart of Application default/platform (`vela workflow restart platform -n default`)",
		{Kind: pkgaddon.TriggerDefinitionChange, Application: platform}:   "the next change to a definition Application default/platform uses, since it follows definition changes (app.oam.dev/autoUpdate, or vela-core's --application-default-auto-update), such as a vela-core upgrade that ships a new addon ComponentDefinition",
	} {
		assert.Equal(t, want, describeRenderTrigger("kit", trigger))
	}
}

func TestFormatRenderDrift(t *testing.T) {
	assert.Empty(t, formatRenderDrift("kit", pkgaddon.Status{}), "nothing without drift")

	got := formatRenderDrift("kit", pkgaddon.Status{RenderDrift: &pkgaddon.RenderDrift{
		Changes: []pkgaddon.FactChange{
			{Fact: "kubernetes", From: "v1.31.2", To: "v1.32.0"},
			{Fact: "featureGates.EnableGlobalPolicies", From: "false", To: "true"},
		},
		AppliesAt: []pkgaddon.RenderTrigger{{Kind: pkgaddon.TriggerAddonUpgrade}, {Kind: pkgaddon.TriggerAddonEnableChangedParameters}},
	}})
	assert.Equal(t, "==> Rendered against an older cluster\n"+
		"  kubernetes v1.31.2 -> v1.32.0\n"+
		"  featureGates.EnableGlobalPolicies false -> true\n"+
		"The plan is unaffected: applying the cluster as it is now only re-renders the templates.\n"+
		"It applies at:\n"+
		"  - the next `vela addon upgrade kit`\n"+
		"  - the next `vela addon enable kit` with changed parameters\n", got)

	got = formatRenderDrift("kit", pkgaddon.Status{RenderDrift: &pkgaddon.RenderDrift{
		Changes:   []pkgaddon.FactChange{{Fact: "kubernetes", From: "v1.31.2", To: "v1.30.4"}},
		Unmet:     "addon system requirement not met: addon crossplane needs Kubernetes >=1.31.0; the cluster is v1.30.4 (requirements[0])",
		AppliesAt: []pkgaddon.RenderTrigger{{Kind: pkgaddon.TriggerApplicationRestart, Application: &pkgaddon.ApplicationRef{Namespace: "default", Name: "platform"}}},
	}})
	assert.Equal(t, "==> Rendered against an older cluster\n"+
		"  kubernetes v1.31.2 -> v1.30.4\n"+
		"The plan is unaffected: applying the cluster as it is now only re-renders the templates.\n"+
		"The next render fails: addon system requirement not met: addon crossplane needs Kubernetes >=1.31.0; the cluster is v1.30.4 (requirements[0])\n"+
		"It applies at:\n"+
		"  - a restart of Application default/platform (`vela workflow restart platform -n default`)\n", got)

	assert.Equal(t, "Could not compare the cluster with the one addon kit rendered against: boom\n",
		formatRenderDrift("kit", pkgaddon.Status{RenderDriftError: "boom"}))
}

func TestFormatRecordedPlan(t *testing.T) {
	app := &v1beta1.Application{ObjectMeta: metav1.ObjectMeta{Name: "addon-kit"}}
	got, err := formatRecordedPlan(app)
	require.NoError(t, err)
	assert.Empty(t, got, "an addon without metadata.cue records no plan")

	require.NoError(t, pkgaddon.RecordPlan(app, &pkgaddon.Plan{Addon: "kit", Version: "1.0.0", Scenarios: map[string]bool{"flux": true, "argo": false},
		Dependencies: []pkgaddon.PlannedDependency{{Name: "fluxcd", Version: ">=2.3.0", Scenarios: []string{"flux"}}}}))
	got, err = formatRecordedPlan(app)
	require.NoError(t, err)
	assert.Equal(t, "==> Plan\n"+
		"  Scenarios     flux; not: argo\n"+
		"  Dependencies  fluxcd >=2.3.0 (flux)\n", got)

	app.Annotations[pkgaddon.AnnotationAddonPlan] = "{"
	_, err = formatRecordedPlan(app)
	require.Error(t, err)
}

func TestFormatPendingDefinitions(t *testing.T) {
	assert.Empty(t, formatPendingDefinitions("kit", nil))
	got := formatPendingDefinitions("kit", []pkgaddon.DefinitionRef{{Kind: "TraitDefinition", Name: "kit-route"}, {Kind: "ComponentDefinition", Name: "kit-db"}})
	assert.Equal(t, "Definitions held until addon kit's workflow succeeds (other Applications cannot use them yet; "+
		"\"vela def list\" shows them PENDING, with the reason in addons.oam.dev/pending-reason):\n"+
		"  TraitDefinition kit-route\n  ComponentDefinition kit-db\n", got)
}
