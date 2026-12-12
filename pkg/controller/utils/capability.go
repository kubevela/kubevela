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

package utils

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/pkg/errors"
	"golang.org/x/crypto/ssh"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	commontypes "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/schema"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/terraform"
)

// data types of parameter value
const (
	TerraformVariableString string = "string"
	TerraformVariableNumber string = "number"
	TerraformVariableBool   string = "bool"
	TerraformVariableList   string = "list"
	TerraformVariableTuple  string = "tuple"
	TerraformVariableMap    string = "map"
	TerraformVariableObject string = "object"
	TerraformVariableNull   string = ""
	TerraformVariableAny    string = "any"

	TerraformListTypePrefix   string = "list("
	TerraformTupleTypePrefix  string = "tuple("
	TerraformMapTypePrefix    string = "map("
	TerraformObjectTypePrefix string = "object("
	TerraformSetTypePrefix    string = "set("

	typeTraitDefinition        = "trait"
	typeComponentDefinition    = "component"
	typeWorkflowStepDefinition = "workflowstep"
	typePolicyStepDefinition   = "policy"
	typeSourceDefinition       = "source"
)

const (
	// GitCredsKnownHosts is a key in git credentials secret
	GitCredsKnownHosts string = "known_hosts"
)

// ErrNoSectionParameterInCue means there is not parameter section in Cue template of a workload
type ErrNoSectionParameterInCue struct {
	capName string
}

func (e ErrNoSectionParameterInCue) Error() string {
	return fmt.Sprintf("capability %s doesn't contain section `parameter`", e.capName)
}

// CapabilityDefinitionInterface is the interface for Capability (WorkloadDefinition and TraitDefinition)
type CapabilityDefinitionInterface interface {
	GetCapabilityObject(ctx context.Context, k8sClient client.Client, namespace, name string) (*types.Capability, error)
	GetOpenAPISchema(ctx context.Context, k8sClient client.Client, namespace, name string) ([]byte, error)
}

// CapabilityComponentDefinition is the struct for ComponentDefinition
type CapabilityComponentDefinition struct {
	Name                string                      `json:"name"`
	ComponentDefinition v1beta1.ComponentDefinition `json:"componentDefinition"`

	WorkloadType    util.WorkloadType `json:"workloadType"`
	WorkloadDefName string            `json:"workloadDefName"`

	Terraform *commontypes.Terraform `json:"terraform"`
	CapabilityBaseDefinition
}

// NewCapabilityComponentDef will create a CapabilityComponentDefinition
func NewCapabilityComponentDef(componentDefinition *v1beta1.ComponentDefinition) CapabilityComponentDefinition {
	var def CapabilityComponentDefinition
	def.Name = componentDefinition.Name
	if componentDefinition.Spec.Workload.Definition == (commontypes.WorkloadGVK{}) && componentDefinition.Spec.Workload.Type != "" {
		def.WorkloadType = util.ReferWorkload
		def.WorkloadDefName = componentDefinition.Spec.Workload.Type
	}
	if componentDefinition.Spec.Schematic != nil {
		if componentDefinition.Spec.Schematic.Terraform != nil {
			def.WorkloadType = util.TerraformDef
			def.Terraform = componentDefinition.Spec.Schematic.Terraform
		}
	}
	def.ComponentDefinition = *componentDefinition.DeepCopy()
	return def
}

// GetOpenAPISchema gets OpenAPI v3 schema by WorkloadDefinition name
func (def *CapabilityComponentDefinition) GetOpenAPISchema(ctx context.Context, name string) ([]byte, error) {
	openAPI, _, err := def.parameterSchemas(ctx, name)
	return openAPI, err
}

// parameterSchemas generates the OpenAPI and default UI schemas of the definition's parameter.
func (def *CapabilityComponentDefinition) parameterSchemas(ctx context.Context, name string) ([]byte, []byte, error) {
	capability, err := appfile.ConvertTemplateJSON2Object(name, def.ComponentDefinition.Spec.Extension, def.ComponentDefinition.Spec.Schematic)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to convert ComponentDefinition to Capability Object")
	}
	return getParameterSchemas(ctx, capability)
}

// GetOpenAPISchemaFromTerraformComponentDefinition gets OpenAPI v3 schema by WorkloadDefinition name
func GetOpenAPISchemaFromTerraformComponentDefinition(configuration string) ([]byte, error) {
	schemas := make(map[string]*openapi3.Schema)
	var required []string
	variables, _, err := common.ParseTerraformVariables(configuration)
	if err != nil {
		return nil, errors.Wrap(err, "failed to generate capability properties")
	}
	for k, v := range variables {
		var schema *openapi3.Schema
		switch v.Type {
		case TerraformVariableString:
			schema = openapi3.NewStringSchema()
		case TerraformVariableNumber:
			schema = openapi3.NewFloat64Schema()
		case TerraformVariableBool:
			schema = openapi3.NewBoolSchema()
		case TerraformVariableList, TerraformVariableTuple:
			schema = openapi3.NewArraySchema()
		case TerraformVariableMap, TerraformVariableObject:
			schema = openapi3.NewObjectSchema()
		case TerraformVariableAny:
			switch v.Default.(type) {
			case []interface{}:
				schema = openapi3.NewArraySchema()
			case map[string]interface{}:
				schema = openapi3.NewObjectSchema()
			}
		case TerraformVariableNull:
			switch v.Default.(type) {
			case nil, string:
				schema = openapi3.NewStringSchema()
			case []interface{}:
				schema = openapi3.NewArraySchema()
			case map[string]interface{}:
				schema = openapi3.NewObjectSchema()
			case int, float64:
				schema = openapi3.NewFloat64Schema()
			default:
				return nil, fmt.Errorf("null type variable is NOT supported, please specify a type for the variable: %s", v.Name)
			}
		}

		// To identify unusual list type
		if schema == nil {
			switch {
			case strings.HasPrefix(v.Type, TerraformListTypePrefix) || strings.HasPrefix(v.Type, TerraformTupleTypePrefix) ||
				strings.HasPrefix(v.Type, TerraformSetTypePrefix):
				schema = openapi3.NewArraySchema()
			case strings.HasPrefix(v.Type, TerraformMapTypePrefix) || strings.HasPrefix(v.Type, TerraformObjectTypePrefix):
				schema = openapi3.NewObjectSchema()
			default:
				return nil, fmt.Errorf("the type `%s` of variable %s is NOT supported", v.Type, v.Name)
			}
		}
		schema.Title = k
		if v.Required {
			required = append(required, k)
		}
		if v.Default != nil {
			schema.Default = v.Default
		}
		schema.Description = v.Description
		schemas[v.Name] = schema
	}

	otherProperties := parseOtherProperties4TerraformDefinition()
	for k, v := range otherProperties {
		schemas[k] = v
	}

	return generateJSONSchemaWithRequiredProperty(schemas, required)
}

// GetTerraformConfigurationFromRemote gets Terraform Configuration(HCL) for a definition with
// no namespace. It keeps the existing signature; callers that know the definition's namespace,
// the controller and the docs generator, use GetTerraformConfigurationFromRemoteFor.
func GetTerraformConfigurationFromRemote(name, remoteURL, remotePath string, sshPublicKey *gitssh.PublicKeys) (string, error) {
	return GetTerraformConfigurationFromRemoteFor("", name, remoteURL, remotePath, sshPublicKey)
}

// GetTerraformConfigurationFromRemoteFor gets the Terraform configuration (HCL) of the
// definition namespace/name from its remote module.
//
// The clone is cached per definition, under ~/.vela/terraform/<namespace>/<name>/<identity>.
// The identity is a SHA-256 over the namespace, the name, the full URL (userinfo included)
// and the SSH key, so a clone made with one definition's credentials is never served to a
// definition in another namespace, or to one that presents different or no credentials: those
// clone for themselves, and fail if the repository needs credentials they lack. A definition
// keeps one clone: a new identity removes the definition's older ones. The clone is made in a
// temporary directory and renamed into place, and one definition's lookups are serialised, so
// no reconcile can replace a clone between its validation and its read. With
// --legacy-terraform-shared-cache=audit or on, a definition whose own clone fails reads a
// same-named definition's clone of the same repository instead.
func GetTerraformConfigurationFromRemoteFor(namespace, name, remoteURL, remotePath string, sshPublicKey *gitssh.PublicKeys) (string, error) {
	return getTerraformConfigurationFromRemote(context.Background(), namespace, name, remoteURL, remotePath, sshPublicKey)
}

// FlagTerraformSharedCache is --legacy-terraform-shared-cache: whether a remote Terraform
// module whose own clone fails may be read from a same-named definition's clone of it.
const FlagTerraformSharedCache = "terraform-shared-cache"

// LegacyTerraformSharedCache is --legacy-terraform-shared-cache.
var LegacyTerraformSharedCache = legacy.Off

func getTerraformConfigurationFromRemote(ctx context.Context, namespace, name, remoteURL, remotePath string, sshPublicKey *gitssh.PublicKeys) (string, error) {
	if err := validateModuleName(name); err != nil {
		return "", err
	}
	if err := validateModuleName(moduleCacheNamespaceDir(namespace)); err != nil {
		return "", errors.Errorf("invalid Terraform module namespace %q", namespace)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	conf, cloneFailed, err := readOwnModuleClone(userHome, namespace, name, remoteURL, remotePath, sshPublicKey)
	if !cloneFailed || !LegacyTerraformSharedCache.Allows() {
		return conf, err
	}
	shared, from, ok := readSharedModuleClone(userHome, namespace, name, remoteURL, remotePath)
	if !ok {
		return "", err
	}
	detail := fmt.Sprintf("Terraform module %s for definition %s/%s is read from the clone made for definition %s/%s, as its own clone failed",
		redactURLCredentials(remoteURL), namespace, name, from, name)
	// Any mode but audit or on returned above, with the definition's own clone error and
	// nothing about other namespaces' clones; audit reports the use here.
	_ = LegacyTerraformSharedCache.Check(ctx, nil, nil, FlagTerraformSharedCache, detail)
	return shared, nil
}

// readOwnModuleClone reads the module from the definition's own clone, cloning it first when
// needed. cloneFailed reports that the clone, not the read, failed.
func readOwnModuleClone(userHome, namespace, name, remoteURL, remotePath string, sshPublicKey *gitssh.PublicKeys) (conf string, cloneFailed bool, err error) {
	defDir, cachePath := moduleCachePaths(userHome, namespace, name, remoteURL, sshPublicKey)

	unlock := lockModuleCache(defDir)
	defer unlock()

	// Reuse the cache only when it is populated AND was cloned from the same URL.
	// Otherwise (empty, a changed URL, or a missing marker) re-clone, so a
	// definition repointed at a different repository does not keep serving the old
	// tree. See GHSA-fmgp-q6jx-gg3x.
	if !cacheMatchesRemote(cachePath, remoteURL) {
		klog.InfoS("cloning remote Terraform module", "module", name, "namespace", namespace, "url", redactURLCredentials(remoteURL), "cache", cachePath)
		if err = cloneTerraformModuleInto(defDir, cachePath, remoteURL, sshPublicKey); err != nil {
			// Do not leave a partial or oversized clone behind for the next reconcile.
			klog.ErrorS(err, "failed to clone remote Terraform module", "module", name, "namespace", namespace, "url", redactURLCredentials(remoteURL))
			_ = os.RemoveAll(defDir)
			return "", true, err
		}
		recordCacheRemote(cachePath, remoteURL)
	}
	conf, err = readTerraformConfigFromRepo(cachePath, remotePath)
	if err != nil {
		// Drop the cached clone on any rejection or read failure so a corrected or
		// replaced repository is re-cloned next time, rather than the controller
		// re-reading a poisoned or stale tree forever. Wiping on a transient read
		// error only costs one bounded re-clone, which beats risking a stuck poison.
		klog.InfoS("evicting Terraform module cache after a failed read", "module", name, "namespace", namespace, "cache", cachePath, "err", err.Error())
		_ = os.RemoveAll(defDir)
		return "", false, err
	}
	return conf, false, nil
}

// readSharedModuleClone reads the module from a clone made for a same-named definition in
// another namespace, recorded as cloned from remoteURL, and returns that namespace.
func readSharedModuleClone(userHome, namespace, name, remoteURL, remotePath string) (conf, from string, ok bool) {
	root := filepath.Join(userHome, ".vela", "terraform")
	namespaces, err := os.ReadDir(root)
	if err != nil {
		return "", "", false
	}
	for _, ns := range namespaces {
		if !ns.IsDir() || ns.Name() == moduleCacheNamespaceDir(namespace) {
			continue
		}
		if conf, ok := readModuleCloneIn(filepath.Join(root, ns.Name(), name), remoteURL, remotePath); ok {
			return conf, ns.Name(), true
		}
	}
	return "", "", false
}

// readModuleCloneIn reads the module from any clone in defDir recorded as cloned from remoteURL.
func readModuleCloneIn(defDir, remoteURL, remotePath string) (string, bool) {
	unlock := lockModuleCache(defDir)
	defer unlock()
	clones, err := os.ReadDir(defDir)
	if err != nil {
		return "", false
	}
	for _, c := range clones {
		cachePath := filepath.Join(defDir, c.Name())
		if !c.IsDir() || !cacheMatchesRemote(cachePath, remoteURL) {
			continue
		}
		if conf, err := readTerraformConfigFromRepo(cachePath, remotePath); err == nil {
			return conf, true
		}
	}
	return "", false
}

// moduleCacheNamespaceDir is the cache directory of a namespace; "_" for none.
func moduleCacheNamespaceDir(namespace string) string {
	if namespace == "" {
		return "_"
	}
	return namespace
}

// moduleCachePaths returns a definition's cache directory and the path of its clone for
// remoteURL and sshPublicKey.
func moduleCachePaths(home, namespace, name, remoteURL string, sshPublicKey *gitssh.PublicKeys) (defDir, cachePath string) {
	defDir = filepath.Join(home, ".vela", "terraform", moduleCacheNamespaceDir(namespace), name)
	return defDir, filepath.Join(defDir, moduleCacheIdentity(namespace, name, remoteURL, sshPublicKey))
}

// moduleCacheIdentity names a definition's clone after everything that decides what the clone
// may contain: whose definition it is and which URL and credentials fetched it. The URL is
// hashed whole, userinfo included. The hash names the clone's directory; the .remote-url marker
// beside it holds the URL with its credentials removed.
func moduleCacheIdentity(namespace, name, remoteURL string, sshPublicKey *gitssh.PublicKeys) string {
	h := sha256.New()
	for _, part := range []string{namespace, name, remoteURL} {
		_, _ = fmt.Fprintf(h, "%d:%s\n", len(part), part)
	}
	if sshPublicKey != nil {
		_, _ = fmt.Fprintf(h, "user:%s\n", sshPublicKey.User)
		if sshPublicKey.Signer != nil {
			_, _ = h.Write(sshPublicKey.Signer.PublicKey().Marshal())
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

type moduleCacheLock struct {
	mu    sync.Mutex
	users int
}

var (
	moduleCacheLocksMu sync.Mutex
	moduleCacheLocks   = map[string]*moduleCacheLock{} // definition cache directory -> lock
)

// lockModuleCache serialises the lookups of one definition's cache directory and returns the
// unlock. A lock is dropped when its last user unlocks, so definitions created and deleted
// over time do not grow the map.
func lockModuleCache(dir string) func() {
	moduleCacheLocksMu.Lock()
	l := moduleCacheLocks[dir]
	if l == nil {
		l = &moduleCacheLock{}
		moduleCacheLocks[dir] = l
	}
	l.users++
	moduleCacheLocksMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		moduleCacheLocksMu.Lock()
		if l.users--; l.users == 0 {
			delete(moduleCacheLocks, dir)
		}
		moduleCacheLocksMu.Unlock()
	}
}

// cloneTerraformModuleInto replaces the definition's clones in defDir with a fresh clone at
// cachePath. It clones into a temporary directory beside it and renames that into place once
// the clone is complete and within limits.
func cloneTerraformModuleInto(defDir, cachePath, remoteURL string, sshPublicKey *gitssh.PublicKeys) error {
	if err := os.RemoveAll(defDir); err != nil {
		return err
	}
	if err := os.MkdirAll(defDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(defDir, ".clone-")
	if err != nil {
		return err
	}
	if err := cloneTerraformModule(tmp, remoteURL, sshPublicKey); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, cachePath)
}

// cacheRemoteMarkerSuffix names the sibling file that records the remote a cached
// Terraform module was cloned from, used to detect a changed remote. A
// credential-stripped form of the URL is stored (see redactURLCredentials) so the
// marker never persists secrets embedded in an authenticated Git URL.
const cacheRemoteMarkerSuffix = ".remote-url"

// validateModuleName rejects names that could steer the cache path (and the
// os.RemoveAll that cleans it) outside the module cache directory. Callers pass a
// Kubernetes object name, but the check keeps that guarantee local and explicit.
func validateModuleName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return errors.Errorf("invalid Terraform module name %q", name)
	}
	return nil
}

// cacheMatchesRemote reports whether cachePath holds a Git repository recorded as cloned from
// remoteURL. Anything else (empty, not a repository, a changed URL, or a missing marker) is
// cloned afresh.
func cacheMatchesRemote(cachePath, remoteURL string) bool {
	if _, err := git.PlainOpen(cachePath); err != nil {
		return false
	}
	recorded, err := os.ReadFile(filepath.Clean(cachePath + cacheRemoteMarkerSuffix))
	if err != nil {
		return false
	}
	return string(recorded) == redactURLCredentials(remoteURL)
}

// recordCacheRemote records the remote a freshly cloned module came from. It stores a
// credential-stripped URL so the marker never persists secrets that an authenticated
// Git URL may embed.
func recordCacheRemote(cachePath, remoteURL string) {
	if err := os.WriteFile(cachePath+cacheRemoteMarkerSuffix, []byte(redactURLCredentials(remoteURL)), 0600); err != nil {
		klog.ErrorS(err, "failed to record Terraform module remote URL", "cache", cachePath)
	}
}

// redactURLCredentials strips any embedded userinfo (a username, password, or token)
// from a URL so it is safe to log and persist. Authenticated HTTPS Git URLs can carry
// credentials in the userinfo; scp-style SSH URLs ("git@host:path") fail url.Parse but
// authenticate with keys, so they carry no secret. The same stripped form is used for
// logging and for the cache marker, so record and match stay consistent.
func redactURLCredentials(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		u.User = nil
		return u.String()
	}
	// url.Parse failed (typically scp-style SSH). Strip a leading "user@" defensively
	// in case a malformed URL still embeds credentials before the host.
	if _, after, found := strings.Cut(raw, "@"); found {
		return after
	}
	return raw
}

const (
	// cloneTimeout bounds the network fetch of a remote Terraform module clone, so a
	// slow or oversized attacker-supplied repository cannot hang the controller.
	cloneTimeout = 2 * time.Minute
	// maxCloneBytes and maxCloneEntries cap the on-disk footprint of a cloned remote
	// Terraform module (modules are small). The clone is bare, so what is on disk is
	// Git's compressed objects, never a checked-out tree; the caps bound what is kept
	// (an oversized clone is rejected and removed by the caller).
	maxCloneBytes int64 = 64 << 20 // 64 MiB
	// maxCloneEntries counts every filesystem entry (files, directories, and
	// symlinks), so a tree of many empty directories or symlinks cannot bypass the
	// bound and exhaust inodes.
	maxCloneEntries = 50000
)

// cloneTerraformModule bare-clones the latest commit of remoteURL into cachePath under a fetch
// timeout, then rejects an oversized clone. Nothing is checked out: the configuration is read
// from Git's objects (readTerraformConfigFromRepo), so a repository of large or highly
// compressible files costs only its compressed pack.
func cloneTerraformModule(cachePath, remoteURL string, sshPublicKey *gitssh.PublicKeys) error {
	ctx, cancel := context.WithTimeout(context.Background(), cloneTimeout)
	defer cancel()

	cloneOptions := &git.CloneOptions{
		URL:          remoteURL,
		Progress:     os.Stdout,
		Depth:        1,
		SingleBranch: true,
	}
	if sshPublicKey != nil {
		cloneOptions.Auth = sshPublicKey
	}
	if _, err := git.PlainCloneContext(ctx, cachePath, true, cloneOptions); err != nil {
		return errors.Wrap(err, "failed to clone remote Terraform configuration")
	}
	return ensureDirWithinLimits(cachePath, maxCloneBytes, maxCloneEntries)
}

// ensureDirWithinLimits returns an error as soon as the entries under root exceed
// maxEntries in count or the regular files exceed maxBytes in total size. Every
// entry (regular files, directories, and symlinks) counts toward maxEntries, so a
// tree of many directories or symlinks cannot slip past the bound and exhaust
// inodes; only regular files contribute to the byte total. It counts everything
// under root (including .git, by design) and does not follow symlinks. The caps
// bound the retained clone, not peak disk during the clone (see maxCloneBytes).
func ensureDirWithinLimits(root string, maxBytes int64, maxEntries int) error {
	var (
		total   int64
		entries int
	)
	return filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries++
		if entries > maxEntries {
			return errors.Errorf("remote Terraform repository exceeds the maximum allowed entry count of %d", maxEntries)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		if total > maxBytes {
			return errors.Errorf("remote Terraform repository exceeds the maximum allowed size of %d bytes", maxBytes)
		}
		return nil
	})
}

// moduleDir is the tree at dir under the tree root, each tree on the way read through
// boundedTree, or nil when dir is not a directory of the module. A symlink is not a directory:
// Git keeps it as a file.
func moduleDir(repo *git.Repository, root plumbing.Hash, dir string) (*object.Tree, error) {
	tree, err := boundedTree(repo, root)
	if err != nil {
		return nil, err
	}
	if dir == "." {
		return tree, nil
	}
	for _, part := range strings.Split(dir, "/") {
		entry, err := tree.FindEntry(part)
		if errors.Is(err, object.ErrEntryNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, errors.Wrap(err, "failed to read the cloned Terraform module")
		}
		if entry.Mode != filemode.Dir {
			return nil, nil
		}
		if tree, err = boundedTree(repo, entry.Hash); err != nil {
			return nil, err
		}
	}
	return tree, nil
}

// boundedTree decodes the tree object hash, refusing one larger than maxTreeObjectBytes before
// decoding it.
func boundedTree(repo *git.Repository, hash plumbing.Hash) (*object.Tree, error) {
	obj, err := repo.Storer.EncodedObject(plumbing.TreeObject, hash)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read the cloned Terraform module")
	}
	if obj.Size() > maxTreeObjectBytes {
		return nil, errors.Errorf("remote Terraform module tree %s is too large to read (%d bytes, at most %d)", hash, obj.Size(), maxTreeObjectBytes)
	}
	return object.DecodeTree(repo.Storer, obj)
}

// boundedCommit decodes the commit object hash, refusing one larger than maxCommitObjectBytes
// before decoding it.
func boundedCommit(repo *git.Repository, hash plumbing.Hash) (*object.Commit, error) {
	obj, err := repo.Storer.EncodedObject(plumbing.CommitObject, hash)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read the cloned Terraform module")
	}
	if obj.Size() > maxCommitObjectBytes {
		return nil, errors.Errorf("remote Terraform module commit %s is too large to read (%d bytes, at most %d)", hash, obj.Size(), maxCommitObjectBytes)
	}
	return object.DecodeCommit(repo.Storer, obj)
}

// maxCommitObjectBytes caps the decoded size of the commit read for the configuration. The clone's
// pack is bounded, but a commit message compresses well, so one could decode far larger.
var maxCommitObjectBytes int64 = 1 << 20 // 1 MiB

// maxTerraformConfigBytes caps how much of a remote Terraform configuration
// file the loader will read. HCL configurations are small, so the cap stops a
// malicious or compromised repository from steering the read at an unbounded
// source (for example a variables.tf symlinked to /dev/zero) and OOM-killing
// the controller. See GHSA-fmgp-q6jx-gg3x.
const maxTerraformConfigBytes int64 = 1 << 20 // 1 MiB

// errTerraformConfigTooLarge builds the error returned when a candidate
// configuration file exceeds maxTerraformConfigBytes.
func errTerraformConfigTooLarge(path string, maxSize int64) error {
	return errors.Errorf("refusing to read Terraform configuration %q: exceeds the maximum allowed size of %d bytes", path, maxSize)
}

// maxTreeObjectBytes caps the decoded size of each Git tree read on the way to the configuration.
// The clone's pack is bounded, but a tree compresses well, so one with millions of entries could
// still exhaust memory if decoded whole.
var maxTreeObjectBytes int64 = 1 << 20 // 1 MiB

// readTerraformConfigFromRepo reads variables.tf, or main.tf as a fallback, at remotePath in the
// latest commit of the bare clone at cachePath, from Git's objects. remotePath is relative to the
// module's root, a leading slash included, and must stay within it; a symlink or other non-file
// entry is refused, and so is a file larger than maxTerraformConfigBytes, before it is read.
func readTerraformConfigFromRepo(cachePath, remotePath string) (string, error) {
	dir := path.Clean(strings.TrimLeft(remotePath, "/"))
	if dir == ".." || strings.HasPrefix(dir, "../") {
		return "", errors.Errorf("refusing to read Terraform configuration outside the module: %q", remotePath)
	}
	repo, err := git.PlainOpen(cachePath)
	if err != nil {
		return "", errors.Wrap(err, "failed to open the cloned Terraform module")
	}
	head, err := repo.Head()
	if err != nil {
		return "", errors.Wrap(err, "failed to read the cloned Terraform module")
	}
	commit, err := boundedCommit(repo, head.Hash())
	if err != nil {
		return "", err
	}
	tree, err := moduleDir(repo, commit.TreeHash, dir)
	if err != nil {
		return "", err
	}
	for _, name := range []string{"variables.tf", "main.tf"} {
		file := path.Join(dir, name)
		if tree == nil {
			break
		}
		entry, err := tree.FindEntry(name)
		if errors.Is(err, object.ErrEntryNotFound) {
			continue
		}
		if err != nil {
			return "", errors.Wrap(err, "failed to read the cloned Terraform module")
		}
		switch entry.Mode {
		case filemode.Regular, filemode.Executable:
		case filemode.Symlink:
			return "", errors.Errorf("refusing to read symlinked Terraform configuration %q", file)
		default:
			return "", errors.Errorf("refusing to read non-regular Terraform configuration %q", file)
		}
		blob, err := repo.BlobObject(entry.Hash)
		if err != nil {
			return "", errors.Wrap(err, "failed to read Terraform configuration")
		}
		if blob.Size > maxTerraformConfigBytes {
			return "", errTerraformConfigTooLarge(file, maxTerraformConfigBytes)
		}
		r, err := blob.Reader()
		if err != nil {
			return "", errors.Wrap(err, "failed to read Terraform configuration")
		}
		content, err := io.ReadAll(io.LimitReader(r, maxTerraformConfigBytes+1))
		_ = r.Close()
		if err != nil {
			return "", errors.Wrap(err, "failed to read Terraform configuration")
		}
		if int64(len(content)) > maxTerraformConfigBytes {
			return "", errTerraformConfigTooLarge(file, maxTerraformConfigBytes)
		}
		return string(content), nil
	}
	return "", errors.New("failed to find main.tf or variables.tf in Terraform configurations of the remote repository")
}

func parseOtherProperties4TerraformDefinition() map[string]*openapi3.Schema {
	otherProperties := make(map[string]*openapi3.Schema)

	// 1. writeConnectionSecretToRef
	secretName := openapi3.NewStringSchema()
	secretName.Title = "name"
	secretName.Description = terraform.TerraformSecretNameDescription

	secretNamespace := openapi3.NewStringSchema()
	secretNamespace.Title = "namespace"
	secretNamespace.Description = terraform.TerraformSecretNamespaceDescription

	secret := openapi3.NewObjectSchema()
	secret.Title = terraform.TerraformWriteConnectionSecretToRefName
	secret.Description = terraform.TerraformWriteConnectionSecretToRefDescription
	secret.Properties = openapi3.Schemas{
		"name":      &openapi3.SchemaRef{Value: secretName},
		"namespace": &openapi3.SchemaRef{Value: secretNamespace},
	}
	secret.Required = []string{"name"}

	otherProperties[terraform.TerraformWriteConnectionSecretToRefName] = secret

	// 2. providerRef
	providerName := openapi3.NewStringSchema()
	providerName.Title = "name"
	providerName.Description = "The name of the Terraform Cloud provider"

	providerNamespace := openapi3.NewStringSchema()
	providerNamespace.Title = "namespace"
	providerNamespace.Default = "default"
	providerNamespace.Description = "The namespace of the Terraform Cloud provider"

	var providerRefName = "providerRef"
	provider := openapi3.NewObjectSchema()
	provider.Title = providerRefName
	provider.Description = "specifies the Provider"
	provider.Properties = openapi3.Schemas{
		"name":      &openapi3.SchemaRef{Value: providerName},
		"namespace": &openapi3.SchemaRef{Value: providerNamespace},
	}
	provider.Required = []string{"name"}

	otherProperties[providerRefName] = provider

	// 3. deleteResource
	var deleteResourceName = "deleteResource"
	deleteResource := openapi3.NewBoolSchema()
	deleteResource.Title = deleteResourceName
	deleteResource.Description = "DeleteResource will determine whether provisioned cloud resources will be deleted when application is deleted"
	deleteResource.Default = true
	otherProperties[deleteResourceName] = deleteResource

	// 4. region
	var regionName = "region"
	region := openapi3.NewStringSchema()
	region.Title = regionName
	region.Description = "Region is cloud provider's region. It will override providerRef"
	otherProperties[regionName] = region

	return otherProperties

}

func generateJSONSchemaWithRequiredProperty(schemas map[string]*openapi3.Schema, required []string) ([]byte, error) {
	s := openapi3.NewObjectSchema().WithProperties(schemas)
	if len(required) > 0 {
		s.Required = required
	}
	b, err := s.MarshalJSON()
	if err != nil {
		return nil, errors.Wrap(err, "cannot marshal generated schema into json")
	}
	return b, nil
}

// GetGitSSHPublicKey reads the SSH key a remote Terraform definition clones with from the Secret
// gitCredentialsSecretReference names, in namespace, the definition's own: the controller reads
// it with its own rights, so a Secret elsewhere is refused. The key checks the remote against the
// Secret's own known hosts.
func GetGitSSHPublicKey(ctx context.Context, k8sClient client.Client, gitCredentialsSecretReference *v1.SecretReference, namespace string) (*gitssh.PublicKeys, error) {
	gitCredentialsSecretName := gitCredentialsSecretReference.Name
	if ns := gitCredentialsSecretReference.Namespace; ns != "" && ns != namespace {
		return nil, errors.Errorf("git credentials secret %s/%s must be in the definition's namespace %q", ns, gitCredentialsSecretName, namespace)
	}
	gitCredentialsNamespacedName := k8stypes.NamespacedName{Namespace: namespace, Name: gitCredentialsSecretName}

	secret := &v1.Secret{}
	err := k8sClient.Get(ctx, gitCredentialsNamespacedName, secret)
	if err != nil {
		return nil, fmt.Errorf("failed to  get git credentials secret: %w", err)
	}
	needSecretKeys := []string{GitCredsKnownHosts, v1.SSHAuthPrivateKey}
	for _, key := range needSecretKeys {
		if _, ok := secret.Data[key]; !ok {
			err := errors.Errorf("'%s' not in git credentials secret", key)
			return nil, err
		}
	}

	klog.InfoS("Reconcile gitCredentialsSecretReference", "gitCredentialsSecretReference", klog.KRef(namespace, gitCredentialsSecretName))

	sshPrivateKey := secret.Data[v1.SSHAuthPrivateKey]
	publicKey, err := gitssh.NewPublicKeys("git", sshPrivateKey, "")
	if err != nil {
		return nil, fmt.Errorf("failed to generate public key from private key: %w", err)
	}
	callback, err := knownHostsCallback(secret.Data[GitCredsKnownHosts])
	if err != nil {
		return nil, err
	}
	publicKey.HostKeyCallback = callback
	return publicKey, nil
}

// knownHostsCallback checks a host key against knownHosts. The file it is parsed from exists only
// for the call, so concurrent clones never share or overwrite one another's.
func knownHostsCallback(knownHosts []byte) (ssh.HostKeyCallback, error) {
	f, err := os.CreateTemp("", "vela-known-hosts-")
	if err != nil {
		return nil, fmt.Errorf("failed to write known hosts: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(knownHosts)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("failed to write known hosts: %w", err)
	}
	callback, err := gitssh.NewKnownHostsCallback(f.Name())
	if err != nil {
		return nil, fmt.Errorf("failed to read known hosts: %w", err)
	}
	return callback, nil
}

// StoreOpenAPISchema stores OpenAPI v3 schema in ConfigMap from WorkloadDefinition
func (def *CapabilityComponentDefinition) StoreOpenAPISchema(ctx context.Context, k8sClient client.Client, namespace, name, revName string) (string, error) {
	var jsonSchema, uiSchema []byte
	var err error
	switch def.WorkloadType {
	case util.TerraformDef:
		if def.Terraform == nil {
			return "", fmt.Errorf("no Configuration is set in Terraform specification: %s", def.Name)
		}
		configuration := def.Terraform.Configuration
		if def.Terraform.Type == "remote" {
			var publicKey *gitssh.PublicKeys
			publicKey = nil
			if def.Terraform.GitCredentialsSecretReference != nil {
				gitCredentialsSecretReference := def.Terraform.GitCredentialsSecretReference
				publicKey, err = GetGitSSHPublicKey(ctx, k8sClient, gitCredentialsSecretReference, namespace)
				if err != nil {
					return "", fmt.Errorf("issue with gitCredentialsSecretReference %s/%s: %w", gitCredentialsSecretReference.Namespace, gitCredentialsSecretReference.Name, err)
				}
			}
			configuration, err = GetTerraformConfigurationFromRemoteFor(namespace, def.Name, def.Terraform.Configuration, def.Terraform.Path, publicKey)
			if err != nil {
				return "", fmt.Errorf("cannot get Terraform configuration %s from remote: %w", def.Name, err)
			}
		}
		jsonSchema, err = GetOpenAPISchemaFromTerraformComponentDefinition(configuration)
	default:
		switch {
		case def.ComponentDefinition.Spec.Extends == "":
			jsonSchema, uiSchema, err = def.parameterSchemas(ctx, name)
		case def.ComponentDefinition.Spec.Schematic != nil && def.ComponentDefinition.Spec.Schematic.CUE != nil:
			jsonSchema, uiSchema, err = inheritedSchemas(ctx, def.ComponentDefinition.Name,
				def.ComponentDefinition.Spec.Schematic.CUE.Template, inherit.ComponentSurface)
		default:
			// Admission refuses this combination, so it can only reach here from
			// a definition applied before the check existed. Publishing the
			// child's own schema would describe a definition that cannot render.
			err = fmt.Errorf(
				"component definition %s extends %s but has no CUE template, so its parameters cannot be read",
				def.Name, def.ComponentDefinition.Spec.Extends)
		}
	}
	if err != nil {
		return "", fmt.Errorf("failed to generate OpenAPI v3 JSON schema for capability %s: %w", def.Name, err)
	}
	componentDefinition := def.ComponentDefinition
	ownerReference := []metav1.OwnerReference{{
		APIVersion:         componentDefinition.APIVersion,
		Kind:               componentDefinition.Kind,
		Name:               componentDefinition.Name,
		UID:                componentDefinition.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	var outputs map[string]string
	if def.WorkloadType != util.TerraformDef &&
		componentDefinition.Spec.Schematic != nil && componentDefinition.Spec.Schematic.CUE != nil {
		outputs = componentOutputSchemaData(ctx, k8sClient, &componentDefinition)
	}
	cmName, err := def.storeSchemas(ctx, k8sClient, namespace, componentDefinition.Name, typeComponentDefinition, componentDefinition.Labels, nil, jsonSchema, uiSchema, outputs, ownerReference)
	if err != nil {
		return cmName, err
	}

	// Create a configmap to store parameter for each definitionRevision
	defRev := new(v1beta1.DefinitionRevision)
	if err = k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: revName}, defRev); err != nil {
		return "", err
	}
	ownerReference = []metav1.OwnerReference{{
		APIVersion:         defRev.APIVersion,
		Kind:               defRev.Kind,
		Name:               defRev.Name,
		UID:                defRev.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	_, err = def.storeSchemas(ctx, k8sClient, namespace, revName, typeComponentDefinition, defRev.Spec.ComponentDefinition.Labels, nil, jsonSchema, uiSchema, outputs, ownerReference)
	if err != nil {
		return cmName, err
	}
	return cmName, nil
}

// CapabilityTraitDefinition is the Capability struct for TraitDefinition
type CapabilityTraitDefinition struct {
	Name            string                  `json:"name"`
	TraitDefinition v1beta1.TraitDefinition `json:"traitDefinition"`

	DefCategoryType util.WorkloadType `json:"defCategoryType"`

	CapabilityBaseDefinition
}

// NewCapabilityTraitDef will create a CapabilityTraitDefinition
func NewCapabilityTraitDef(traitdefinition *v1beta1.TraitDefinition) CapabilityTraitDefinition {
	var def CapabilityTraitDefinition
	def.Name = traitdefinition.Name //  or def.Name = req.NamespacedName.Name
	def.TraitDefinition = *traitdefinition.DeepCopy()
	return def
}

// GetOpenAPISchema gets OpenAPI v3 schema by TraitDefinition name
func (def *CapabilityTraitDefinition) GetOpenAPISchema(ctx context.Context, name string) ([]byte, error) {
	openAPI, _, err := def.parameterSchemas(ctx, name)
	return openAPI, err
}

// parameterSchemas generates the OpenAPI and default UI schemas of the definition's parameter.
func (def *CapabilityTraitDefinition) parameterSchemas(ctx context.Context, name string) ([]byte, []byte, error) {
	capability, err := appfile.ConvertTemplateJSON2Object(name, def.TraitDefinition.Spec.Extension, def.TraitDefinition.Spec.Schematic)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to convert WorkloadDefinition to Capability Object")
	}
	return getParameterSchemas(ctx, capability)
}

// StoreOpenAPISchema stores OpenAPI v3 schema from TraitDefinition in ConfigMap
func (def *CapabilityTraitDefinition) StoreOpenAPISchema(ctx context.Context, k8sClient client.Client, namespace, name string, revName string) (string, error) {
	var jsonSchema, uiSchema []byte
	var err error
	if def.TraitDefinition.Spec.Extends != "" &&
		def.TraitDefinition.Spec.Schematic != nil && def.TraitDefinition.Spec.Schematic.CUE != nil {
		jsonSchema, uiSchema, err = inheritedSchemas(ctx, def.TraitDefinition.Name,
			def.TraitDefinition.Spec.Schematic.CUE.Template, inherit.TraitSurface)
	} else {
		jsonSchema, uiSchema, err = def.parameterSchemas(ctx, name)
	}
	if err != nil {
		return "", fmt.Errorf("failed to generate OpenAPI v3 JSON schema for capability %s: %w", def.Name, err)
	}

	traitDefinition := def.TraitDefinition
	ownerReference := []metav1.OwnerReference{{
		APIVersion:         traitDefinition.APIVersion,
		Kind:               traitDefinition.Kind,
		Name:               traitDefinition.Name,
		UID:                traitDefinition.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	var outputs map[string]string
	if traitDefinition.Spec.Schematic != nil && traitDefinition.Spec.Schematic.CUE != nil {
		outputs = traitOutputSchemaData(ctx, k8sClient, &traitDefinition)
	}
	cmName, err := def.storeSchemas(ctx, k8sClient, namespace, traitDefinition.Name, typeTraitDefinition, traitDefinition.Labels, traitDefinition.Spec.AppliesToWorkloads, jsonSchema, uiSchema, outputs, ownerReference)
	if err != nil {
		return cmName, err
	}

	// Create a configmap to store parameter for each definitionRevision
	defRev := new(v1beta1.DefinitionRevision)
	if err = k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: revName}, defRev); err != nil {
		return "", err
	}
	ownerReference = []metav1.OwnerReference{{
		APIVersion:         defRev.APIVersion,
		Kind:               defRev.Kind,
		Name:               defRev.Name,
		UID:                defRev.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	_, err = def.storeSchemas(ctx, k8sClient, namespace, revName, typeTraitDefinition, defRev.Spec.TraitDefinition.Labels, defRev.Spec.TraitDefinition.Spec.AppliesToWorkloads, jsonSchema, uiSchema, outputs, ownerReference)
	if err != nil {
		return cmName, err
	}
	return cmName, nil
}

// CapabilityStepDefinition is the Capability struct for WorkflowStepDefinition
type CapabilityStepDefinition struct {
	Name           string                         `json:"name"`
	StepDefinition v1beta1.WorkflowStepDefinition `json:"stepDefinition"`

	CapabilityBaseDefinition
}

// NewCapabilityStepDef will create a CapabilityStepDefinition
func NewCapabilityStepDef(stepdefinition *v1beta1.WorkflowStepDefinition) CapabilityStepDefinition {
	var def CapabilityStepDefinition
	def.Name = stepdefinition.Name
	def.StepDefinition = *stepdefinition.DeepCopy()
	return def
}

// GetOpenAPISchema gets OpenAPI v3 schema by StepDefinition name
func (def *CapabilityStepDefinition) GetOpenAPISchema(ctx context.Context, name string) ([]byte, error) {
	openAPI, _, err := def.parameterSchemas(ctx, name)
	return openAPI, err
}

// parameterSchemas generates the OpenAPI and default UI schemas of the definition's parameter.
func (def *CapabilityStepDefinition) parameterSchemas(ctx context.Context, name string) ([]byte, []byte, error) {
	capability, err := appfile.ConvertTemplateJSON2Object(name, nil, def.StepDefinition.Spec.Schematic)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to convert WorkflowStepDefinition to Capability Object")
	}
	return getParameterSchemas(ctx, capability)
}

// StoreOpenAPISchema stores OpenAPI v3 schema from StepDefinition in ConfigMap
func (def *CapabilityStepDefinition) StoreOpenAPISchema(ctx context.Context, k8sClient client.Client, namespace, name string, revName string) (string, error) {
	jsonSchema, uiSchema, err := def.parameterSchemas(ctx, name)
	if err != nil {
		return "", fmt.Errorf("failed to generate OpenAPI v3 JSON schema for capability %s: %w", def.Name, err)
	}

	stepDefinition := def.StepDefinition
	ownerReference := []metav1.OwnerReference{{
		APIVersion:         stepDefinition.APIVersion,
		Kind:               stepDefinition.Kind,
		Name:               stepDefinition.Name,
		UID:                stepDefinition.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	cmName, err := def.CreateOrUpdateConfigMap(ctx, k8sClient, namespace, stepDefinition.Name, typeWorkflowStepDefinition, stepDefinition.Labels, nil, jsonSchema, uiSchema, ownerReference)
	if err != nil {
		return cmName, err
	}

	// Create a configmap to store parameter for each definitionRevision
	defRev := new(v1beta1.DefinitionRevision)
	if err = k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: revName}, defRev); err != nil {
		return "", err
	}
	ownerReference = []metav1.OwnerReference{{
		APIVersion:         defRev.APIVersion,
		Kind:               defRev.Kind,
		Name:               defRev.Name,
		UID:                defRev.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	_, err = def.CreateOrUpdateConfigMap(ctx, k8sClient, namespace, revName, typeWorkflowStepDefinition, defRev.Spec.WorkflowStepDefinition.Labels, nil, jsonSchema, uiSchema, ownerReference)
	if err != nil {
		return cmName, err
	}
	return cmName, nil
}

// CapabilityPolicyDefinition is the Capability struct for PolicyDefinition
type CapabilityPolicyDefinition struct {
	Name             string                   `json:"name"`
	PolicyDefinition v1beta1.PolicyDefinition `json:"policyDefinition"`

	CapabilityBaseDefinition
}

// NewCapabilityPolicyDef will create a CapabilityPolicyDefinition
func NewCapabilityPolicyDef(policydefinition *v1beta1.PolicyDefinition) CapabilityPolicyDefinition {
	var def CapabilityPolicyDefinition
	def.Name = policydefinition.Name
	def.PolicyDefinition = *policydefinition.DeepCopy()
	return def
}

// GetOpenAPISchema gets OpenAPI v3 schema by StepDefinition name
func (def *CapabilityPolicyDefinition) GetOpenAPISchema(ctx context.Context, name string) ([]byte, error) {
	openAPI, _, err := def.parameterSchemas(ctx, name)
	return openAPI, err
}

// parameterSchemas generates the OpenAPI and default UI schemas of the definition's parameter.
func (def *CapabilityPolicyDefinition) parameterSchemas(ctx context.Context, name string) ([]byte, []byte, error) {
	capability, err := appfile.ConvertTemplateJSON2Object(name, nil, def.PolicyDefinition.Spec.Schematic)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to convert WorkflowStepDefinition to Capability Object")
	}
	return getParameterSchemas(ctx, capability)
}

// StoreOpenAPISchema stores OpenAPI v3 schema from StepDefinition in ConfigMap
func (def *CapabilityPolicyDefinition) StoreOpenAPISchema(ctx context.Context, k8sClient client.Client, namespace, name, revName string) (string, error) {
	jsonSchema, uiSchema, err := def.parameterSchemas(ctx, name)
	if err != nil {
		return "", fmt.Errorf("failed to generate OpenAPI v3 JSON schema for capability %s: %w", def.Name, err)
	}

	policyDefinition := def.PolicyDefinition
	ownerReference := []metav1.OwnerReference{{
		APIVersion:         policyDefinition.APIVersion,
		Kind:               policyDefinition.Kind,
		Name:               policyDefinition.Name,
		UID:                policyDefinition.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	cmName, err := def.CreateOrUpdateConfigMap(ctx, k8sClient, namespace, policyDefinition.Name, typePolicyStepDefinition, policyDefinition.Labels, nil, jsonSchema, uiSchema, ownerReference)
	if err != nil {
		return cmName, err
	}

	// Create a configmap to store parameter for each definitionRevision
	defRev := new(v1beta1.DefinitionRevision)
	if err = k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: revName}, defRev); err != nil {
		return "", err
	}
	ownerReference = []metav1.OwnerReference{{
		APIVersion:         defRev.APIVersion,
		Kind:               defRev.Kind,
		Name:               defRev.Name,
		UID:                defRev.GetUID(),
		Controller:         ptr.To(true),
		BlockOwnerDeletion: ptr.To(true),
	}}
	_, err = def.CreateOrUpdateConfigMap(ctx, k8sClient, namespace, revName, typePolicyStepDefinition, defRev.Spec.PolicyDefinition.Labels, nil, jsonSchema, uiSchema, ownerReference)
	if err != nil {
		return cmName, err
	}
	return cmName, nil
}

// CapabilityBaseDefinition is the base struct for CapabilityWorkloadDefinition and CapabilityTraitDefinition
type CapabilityBaseDefinition struct {
}

// CreateOrUpdateConfigMap creates ConfigMap to store OpenAPI v3 schema or or updates data in ConfigMap
func (def *CapabilityBaseDefinition) CreateOrUpdateConfigMap(ctx context.Context, k8sClient client.Client, namespace,
	definitionName, definitionType string, labels map[string]string, appliedWorkloads []string, jsonSchema, uiSchema []byte, ownerReferences []metav1.OwnerReference) (string, error) {
	return def.storeSchemas(ctx, k8sClient, namespace, definitionName, definitionType, labels, appliedWorkloads, jsonSchema, uiSchema, nil, ownerReferences)
}

// storeSchemas stores a definition's parameter schemas, with any extra keys
// such as its output schemas, in its schema ConfigMap.
func (def *CapabilityBaseDefinition) storeSchemas(ctx context.Context, k8sClient client.Client, namespace,
	definitionName, definitionType string, labels map[string]string, appliedWorkloads []string, jsonSchema, uiSchema []byte, extra map[string]string, ownerReferences []metav1.OwnerReference) (string, error) {
	var data = map[string]string{
		types.OpenapiV3JSONSchema: string(jsonSchema),
	}
	if len(uiSchema) > 0 {
		data[types.DefaultUISchema] = string(uiSchema)
	}
	for k, v := range extra {
		data[k] = v
	}
	return def.storeSchemaConfigMap(ctx, k8sClient, namespace, definitionName, definitionType, labels, appliedWorkloads, data, ownerReferences)
}

// storeSchemaConfigMap creates or replaces the data of a definition's schema ConfigMap.
func (def *CapabilityBaseDefinition) storeSchemaConfigMap(ctx context.Context, k8sClient client.Client, namespace,
	definitionName, definitionType string, labels map[string]string, appliedWorkloads []string, data map[string]string, ownerReferences []metav1.OwnerReference) (string, error) {
	cmName := fmt.Sprintf("%s-%s%s", definitionType, types.CapabilityConfigMapNamePrefix, definitionName)
	var cm v1.ConfigMap
	if labels == nil {
		labels = make(map[string]string)
	}
	labels[types.LabelDefinition] = "schema"
	labels[types.LabelDefinitionName] = definitionName
	annotations := make(map[string]string)
	if appliedWorkloads != nil {
		annotations[types.AnnoDefinitionAppliedWorkloads] = strings.Join(appliedWorkloads, ",")
	}

	// No need to check the existence of namespace, if it doesn't exist, API server will return the error message
	// before it's to be reconciled by ComponentDefinition/TraitDefinition controller.
	err := k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: cmName}, &cm)
	if err != nil && apierrors.IsNotFound(err) {
		cm = v1.ConfigMap{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "v1",
				Kind:       "ConfigMap",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:            cmName,
				Namespace:       namespace,
				OwnerReferences: ownerReferences,
				Labels:          labels,
				Annotations:     annotations,
			},
			Data: data,
		}
		err = k8sClient.Create(ctx, &cm)
		if err != nil {
			return cmName, fmt.Errorf(util.ErrUpdateCapabilityInConfigMap, definitionName, err)
		}
		klog.InfoS("Successfully stored Capability Schema in ConfigMap", "configMap", klog.KRef(namespace, cmName))
		return cmName, nil
	}

	cm.Data = data
	cm.Labels = labels
	cm.Annotations = annotations
	if err = k8sClient.Update(ctx, &cm); err != nil {
		return cmName, fmt.Errorf(util.ErrUpdateCapabilityInConfigMap, definitionName, err)
	}
	klog.InfoS("Successfully update Capability Schema in ConfigMap", "configMap", klog.KRef(namespace, cmName))
	return cmName, nil
}

// getParameterSchemas generates a CUE template's OpenAPI and default UI
// schemas. A template the generator cannot read gets the OpenAPI schema CUE's
// encoder produces, and no UI schema, so VelaUX derives its form as before.
func getParameterSchemas(ctx context.Context, capability types.Capability) ([]byte, []byte, error) {
	ps, err := schema.GenerateParameterSchemas(ctx, capability.CueTemplate)
	if err != nil {
		klog.InfoS("falling back to the CUE OpenAPI encoder", "capability", capability.Name, "err", err.Error())
		openAPI, err := getOpenAPISchema(ctx, capability)
		return openAPI, nil, err
	}
	logFlattened(capability.Name, ps)
	return marshalSchemas(ps)
}

// logFlattened says when a definition's schema was read with its conditions
// flattened: it lists every conditional field, but without the oneOf branches
// and UI conditions the author wrote.
func logFlattened(name string, ps *schema.ParameterSchemas) {
	if ps != nil && ps.Flattened != nil {
		klog.InfoS("parameter schema generated with its conditions flattened: every field is listed, but not its oneOf branches or UI conditions (the schema is marked "+schema.ExtensionConditionsFlattened+")",
			"capability", name, "err", ps.Flattened.Error())
	}
}

// marshalSchemas encodes the generated schemas; a parameter with no fields
// has no UI schema.
func marshalSchemas(ps *schema.ParameterSchemas) ([]byte, []byte, error) {
	openAPI, err := json.Marshal(ps.OpenAPI)
	if err != nil {
		return nil, nil, err
	}
	if len(ps.UI) == 0 {
		return openAPI, nil, nil
	}
	ui, err := json.Marshal(ps.UI)
	if err != nil {
		return nil, nil, err
	}
	return openAPI, ui, nil
}

// getOpenAPISchema is the main function for GetDefinition API
func getOpenAPISchema(ctx context.Context, capability types.Capability) ([]byte, error) {
	s, err := schema.ParsePropertiesToSchema(ctx, capability.CueTemplate)
	if err != nil {
		return nil, err
	}
	klog.Infof("parsed %d properties by %s/%s", len(s.Properties), capability.Type, capability.Name)
	parameter, err := s.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return parameter, nil
}
