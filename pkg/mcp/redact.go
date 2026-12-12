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

package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
)

const (
	// redactedValue replaces anything the redactor removes. It is a fixed
	// string so a reader can tell a removed value from an empty one.
	redactedValue = "[redacted]"
	// maxTextLen caps free-text fields such as messages and reasons. Logs
	// have their own byte budget.
	maxTextLen = 2048
	truncMark  = "...[truncated]"
)

// Redaction here is pattern based and therefore best effort: it removes
// credential shapes that are common in Kubernetes objects, logs and error
// text, and it cannot know that an arbitrary string is a secret. Secret
// objects and ConfigMap data are handled structurally instead, by never
// returning their values.
var (
	// secretKey matches map keys and env names whose values are credentials
	// by convention. The cost of matching on names is that a harmless field
	// such as tokenCount is hidden too.
	secretKey = regexp.MustCompile(`(?i)(passw|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|authorization|cookie|dockerconfigjson|kubeconfig|tls\.key|(?-i:[kK]ey[_-]?[dD]ata(?:[^a-z]|$)|KEY[_-]?DATA(?:[^A-Z]|$))|(^|[^a-z0-9])pass([^a-z0-9]|$)|[_.-]key$)`)

	// secretLine patterns strip credentials that leak into text. Each
	// replacement keeps group 1 (the context that says what was removed)
	// and, for the PEM pattern, group 2. Order matters: the Authorization
	// header runs before the generic key pattern so the scheme word stays.
	secretLine = []struct {
		re   *regexp.Regexp
		repl string
	}{
		{regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?(?:(?:bearer|basic|token)\s+)?)[^\s"',;]+`), "${1}" + redactedValue},
		{regexp.MustCompile(`(?i)(bearer\s+)[a-z0-9._~+/=-]+`), "${1}" + redactedValue},
		{regexp.MustCompile(`(?i)((?:^|[^a-z0-9])[a-z0-9_.-]*(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)[a-z0-9_.-]*["']?\s*[:=]\s*["']?)[^\s"',;&]+`), "${1}" + redactedValue},
		// Key data only as a whole word part, read with its case:
		// tlsKeyDataB64 is a key, keyDatabase is not.
		{regexp.MustCompile(`(?i)((?:^|[^a-z0-9])[a-z0-9_.-]*(?-i:[kK]ey[_-]?[dD]ata(?:[A-Z0-9][A-Za-z0-9]*)?|KEY[_-]?DATA[0-9]*)(?:[_.-][a-z0-9_.-]*)?["']?\s*[:=]\s*["']?)[^\s"',;&]+`), "${1}" + redactedValue},
		{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@"']+:)[^@/\s"']+@`), "${1}" + redactedValue + "@"},
		{regexp.MustCompile(`(?i)([?&](?:access_token|id_token|refresh_token|token|api[_-]?key|apikey|key|secret|client_secret|password|passwd|sig|signature|private_token)=)[^&\s"']+`), "${1}" + redactedValue},
		{regexp.MustCompile(`()\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "${1}" + redactedValue},
		{regexp.MustCompile(`\b(gh[pousr]_)[A-Za-z0-9]{20,}`), "${1}" + redactedValue},
		{regexp.MustCompile(`\b(glpat-)[A-Za-z0-9_-]{20,}`), "${1}" + redactedValue},
		{regexp.MustCompile(`\b(xox[abprs]-)[A-Za-z0-9-]{10,}`), "${1}" + redactedValue},
		{regexp.MustCompile(`\b(sk-)[A-Za-z0-9_-]{20,}`), "${1}" + redactedValue},
		{regexp.MustCompile(`(hooks\.slack\.com/services/)[A-Za-z0-9/]+`), "${1}" + redactedValue},
		{regexp.MustCompile(`\b(AKIA)[0-9A-Z]{16}\b`), "${1}" + redactedValue},
		{regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----)[\s\S]*?(-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----)`), "${1}" + redactedValue + "${2}${3}"},
		// A key cut before its END line: the body is armor headers and
		// base64 lines of at least 16 characters, then one shorter line
		// that is padded or ends the text. Groups 2 and 3 keep the line
		// break after a padded line.
		{regexp.MustCompile(`(-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----)(?:(?:\s*(?:[A-Za-z][A-Za-z-]*: [^\n]*|[A-Za-z0-9+/]{16,}={0,2}))+(?:\s*[A-Za-z0-9+/]*={1,2}(\r?\n|$)|\s*[A-Za-z0-9+/]+\s*$)?|\s*[A-Za-z0-9+/]*={1,2}(\r?\n|$)|\s*[A-Za-z0-9+/]+\s*$)`), "${1}" + redactedValue + "${2}${3}"},
	}

	// pemBase64 matches base64 that starts with an encoded "-----BEGIN",
	// wrapped or not; redactLine decodes it to tell a private key from a
	// certificate. A wrapped line is at least 16 characters, or the last
	// line and padded, in which case the match takes its line break too.
	pemBase64 = regexp.MustCompile(`LS0tLS1CRUdJTi[A-Za-z0-9+/]*(?:\r?\n[ \t]*[A-Za-z0-9+/]{16,})*(?:={1,2}|\r?\n[ \t]*[A-Za-z0-9+/]*={1,2}(?:\r?\n|$))?`)

	// ansiEscape matches terminal control sequences that logs often carry.
	ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[@-Z\\-_]`)

	// embeddedObjectAnnotations hold a serialized copy of an object, Secret
	// data included, so they are dropped rather than redacted.
	embeddedObjectAnnotations = []string{
		"kubectl.kubernetes.io/last-applied-configuration",
		"app.oam.dev/last-applied-configuration",
		"kubevela.io/last-applied-configuration",
		"kapp.k14s.io/original",
	}
)

// redactMap returns a deep copy of v with the values of secret-like keys
// replaced, env-style {name, value} entries redacted when the name is
// secret-like, and every string leaf passed through redactLine. Nested
// maps and lists are walked. A map at any depth that is a core Secret or
// ConfigMap manifest, such as one a k8s-objects component or an override
// policy declares inline, keeps the keys of its payload and none of its
// values: their names say nothing about whether they are credentials.
func redactMap(v any) any {
	return redactWalk(v, false)
}

// redactKeepShape is redactMap for values a definition renders: under a
// secret-like key, lists and maps keep their shape and only their scalar
// leaves are replaced, each by a placeholder of its own type, so the value
// still meets the parameter's declared type.
func redactKeepShape(v any) any {
	return redactWalk(v, true)
}

func redactWalk(v any, keepShape bool) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		secretName := false
		if name, ok := t["name"].(string); ok && secretLikeKey(name) {
			secretName = true
		}
		payload := embeddedPayloadFields(t)
		// Keys come from whoever wrote the object, so they are cleaned like
		// any other text.
		for _, k := range cleanKeysFirst(t) {
			val := t[k]
			// The checks read the key as cleaned for output as well as the
			// key as written, so a hidden character in "token" or "data"
			// cannot carry a value past them.
			key := identKey(k, out)
			switch clean := ident(k); {
			case slices.Contains(embeddedObjectAnnotations, k) || slices.Contains(embeddedObjectAnnotations, clean):
				// an object record nested in another object
				out[key] = redactedValue
			case slices.Contains(payload, k) || slices.Contains(payload, clean):
				out[key] = payloadKeysOnly(val)
			case secretLikeKey(k) && keepShape:
				out[key] = placeholders(val)
			case secretLikeKey(k):
				out[key] = redactedValue
			case secretName && clean == "value":
				out[key] = redactedValue
			default:
				out[key] = redactWalk(val, keepShape)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = redactWalk(val, keepShape)
		}
		return out
	case string:
		if doc, ok := redactEmbeddedDocs(t, keepShape); ok {
			return doc
		}
		return redactLine(t)
	default:
		return v
	}
}

// redactEmbeddedDocs redacts text that holds JSON or YAML objects, such as
// Helm values or a manifest copied into an annotation, the way the same
// objects are redacted as structure. It reports false, and leaves the text
// to the line rules, when the text holds no object or redaction changes
// nothing in it.
func redactEmbeddedDocs(s string, keepShape bool) (string, bool) {
	trimmed := strings.TrimSpace(s)
	asJSON := strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")
	if !asJSON && !strings.Contains(trimmed, "\n") {
		return "", false
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(s), 4096)
	var docs []any
	for {
		var doc any
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", false
		}
		if doc == nil {
			continue
		}
		switch doc.(type) {
		case map[string]any, []any:
		default:
			return "", false
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		return "", false
	}
	changed := false
	parts := make([]string, len(docs))
	for i, doc := range docs {
		red := redactWalk(doc, keepShape)
		if !reflect.DeepEqual(doc, red) {
			changed = true
		}
		var b []byte
		var err error
		if asJSON {
			b, err = json.Marshal(red)
		} else {
			b, err = yaml.Marshal(red)
		}
		if err != nil {
			return "", false
		}
		parts[i] = string(b)
	}
	if !changed {
		return "", false
	}
	if asJSON {
		return strings.Join(parts, "\n"), true
	}
	return strings.Join(parts, "---\n"), true
}

// placeholders replaces every scalar leaf of v with a placeholder of the
// same type: redactedValue for a string, zero for a number, false for a
// bool. Lists keep their length and maps their (cleaned) keys.
func placeholders(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for _, k := range cleanKeysFirst(t) {
			out[identKey(k, out)] = placeholders(t[k])
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = placeholders(val)
		}
		return out
	case nil:
		return nil
	case bool:
		return false
	case float64:
		return float64(0)
	case int64:
		return int64(0)
	case int:
		return 0
	case json.Number:
		return json.Number("0")
	default:
		return redactedValue
	}
}

// redactStringMap redacts labels, annotations and detail maps: embedded
// objects are dropped, secret-like keys and credential-shaped values are
// replaced.
func redactStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	keys := slices.DeleteFunc(cleanKeysFirst(m), func(k string) bool {
		return slices.Contains(embeddedObjectAnnotations, k)
	})
	out := make(map[string]string, len(keys))
	taken := make(map[string]any, len(keys))
	for _, k := range keys {
		// Keys are cleaned for output, so the secret-name check reads the
		// cleaned key too: a hidden character cannot carry a value past it.
		key := identKey(k, taken)
		taken[key] = nil
		if secretLikeKey(k) {
			out[key] = redactedValue
			continue
		}
		if doc, ok := redactEmbeddedDocs(m[k], false); ok {
			out[key] = truncateText(doc)
			continue
		}
		out[key] = text(m[k])
	}
	return out
}

// secretLikeKey reports a key that names a credential, judged on both the
// key as written and the key as cleaned for output.
func secretLikeKey(k string) bool {
	return secretKey.MatchString(k) || secretKey.MatchString(ident(k))
}

// redactObject prepares an object for return: managedFields and
// annotations that embed a serialized object are removed, ConfigMap and
// Secret payloads are reduced to their keys, then the remainder is redacted
// like any other map. Rendered objects go through it as well as live ones,
// so a Secret a definition renders never returns its values.
func redactObject(content map[string]any) map[string]any {
	if meta, ok := content["metadata"].(map[string]any); ok {
		delete(meta, "managedFields")
		if annos, ok := meta["annotations"].(map[string]any); ok {
			for _, a := range embeddedObjectAnnotations {
				delete(annos, a)
			}
		}
	}
	if fields := payloadFields(content); fields != nil {
		for _, field := range fields {
			if data, ok := content[field].(map[string]any); ok {
				names := make([]string, 0, len(data))
				for k := range data {
					names = append(names, k)
				}
				// Sorted, so the same object always reads the same.
				sort.Strings(names)
				keys := make([]any, len(names))
				for i, k := range names {
					keys[i] = k
				}
				content[field+"Keys"] = keys
				delete(content, field)
			}
		}
	}
	out, _ := redactMap(content).(map[string]any)
	return out
}

// embeddedPayloadFields is payloadFields for a manifest found inside
// another object: only a core one (apiVersion v1, or none given) counts, so a
// custom resource whose kind happens to be Secret keeps its fields.
func embeddedPayloadFields(m map[string]any) []string {
	if av, ok := m["apiVersion"]; ok {
		if s, isString := av.(string); !isString || ident(s) != "v1" {
			return nil
		}
	}
	return payloadFields(m)
}

// payloadKeysOnly keeps the keys of a payload map and replaces every value.
// A payload that is not a map is replaced whole.
func payloadKeysOnly(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		if v == nil {
			return nil
		}
		return redactedValue
	}
	out := make(map[string]any, len(m))
	for _, k := range cleanKeysFirst(m) {
		out[identKey(k, out)] = redactedValue
	}
	return out
}

// maxIdentLen caps identifiers: names, types, keys and expressions. The
// longest Kubernetes name is 253 bytes.
const maxIdentLen = 256

// ident cleans a string that names something rather than describing it:
// a component, policy or step name, a definition type, a step's if or
// timeout. Hidden characters are stripped, line breaks and tabs become
// spaces so it stays one line, and it is capped at maxIdentLen bytes.
func ident(s string) string {
	return capIdent(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, sanitize(s)))
}

// capIdent caps s at maxIdentLen bytes, the mark included.
func capIdent(s string) string {
	if len(s) <= maxIdentLen {
		return s
	}
	// The mark counts against the cap.
	n := maxIdentLen - len(truncMark)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + truncMark
}

// displayNames maps each name to the text shown for it: ident(name), unless
// a different name cleans to the same text. Then each colliding name that
// cleaning changes is shown quoted, so two names never read the same and a
// name the cleaning leaves alone keeps its plain form.
func displayNames(lists ...[]string) map[string]string {
	byClean := map[string]map[string]bool{}
	for _, l := range lists {
		for _, n := range l {
			c := ident(n)
			if byClean[c] == nil {
				byClean[c] = map[string]bool{}
			}
			byClean[c][n] = true
		}
	}
	out := map[string]string{}
	for c, raws := range byClean {
		for n := range raws {
			if len(raws) > 1 && n != c {
				out[n] = quoteIdent(n)
				continue
			}
			out[n] = c
		}
	}
	// A quoted form can read the same as a name written that way, or as
	// another capped one. The name shown as written keeps its text; the
	// others take a numbered suffix, in sorted order.
	byShown := map[string][]string{}
	for n, d := range out {
		byShown[d] = append(byShown[d], n)
	}
	for d, names := range byShown {
		if len(names) < 2 {
			continue
		}
		sort.Strings(names)
		sort.SliceStable(names, func(i, j int) bool { return names[i] == d && names[j] != d })
		for i, n := range names[1:] {
			out[n] = d + "#" + strconv.Itoa(i+2)
		}
	}
	return out
}

// quoteIdent is the quoted form of a name, capped like ident. A capped
// name keeps its closing quote: the name is cut before quoting and the
// mark follows the quote.
func quoteIdent(s string) string {
	q := strconv.QuoteToASCII(s)
	if len(q) <= maxIdentLen {
		return q
	}
	limit := maxIdentLen - len(truncMark)
	n := 0
	for i := range s {
		if i > 0 && len(strconv.QuoteToASCII(s[:i])) > limit {
			break
		}
		n = i
	}
	return strconv.QuoteToASCII(s[:n]) + truncMark
}

// displayEach is displayNames' mapping over a list, with ident for a name
// the mapping does not know.
func displayEach(dn map[string]string, in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, n := range in {
		if d, ok := dn[n]; ok {
			out[i] = d
			continue
		}
		out[i] = ident(n)
	}
	return out
}

// componentDisplayNames is displayNames over an Application's component
// names, declared and reported.
func componentDisplayNames(app *v1beta1.Application) map[string]string {
	names := make([]string, 0, len(app.Spec.Components)+len(app.Status.Services))
	for _, c := range app.Spec.Components {
		names = append(names, c.Name)
	}
	for _, s := range app.Status.Services {
		names = append(names, s.Name)
	}
	return displayNames(names)
}

// policyDisplayNames is displayNames over an Application's policy names.
func policyDisplayNames(app *v1beta1.Application) map[string]string {
	names := make([]string, 0, len(app.Spec.Policies))
	for _, p := range app.Spec.Policies {
		names = append(names, p.Name)
	}
	return displayNames(names)
}

// stepDisplayNames is displayNames over an Application's workflow step and
// sub-step names, declared and reported.
func stepDisplayNames(app *v1beta1.Application) map[string]string {
	var names []string
	if wf := app.Spec.Workflow; wf != nil {
		for _, s := range wf.Steps {
			names = append(names, s.Name)
			for _, sub := range s.SubSteps {
				names = append(names, sub.Name)
			}
		}
	}
	if wf := app.Status.Workflow; wf != nil {
		for _, s := range wf.Steps {
			names = append(names, s.Name)
			for _, sub := range s.SubStepsStatus {
				names = append(names, sub.Name)
			}
		}
	}
	return displayNames(names)
}

// displayName is displayEach for one name.
func displayName(dn map[string]string, n string) string {
	return displayEach(dn, []string{n})[0]
}

// cleanKeysFirst returns m's keys in the order identKey must see them: the
// keys cleaning leaves alone first, so each keeps its own name, then the
// rest. Each group is sorted, so the result does not depend on map order.
func cleanKeysFirst[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sort.SliceStable(keys, func(i, j int) bool {
		return ident(keys[i]) == keys[i] && ident(keys[j]) != keys[j]
	})
	return keys
}

// redactedKeyNames maps each key of m to the key redactMap writes it under.
func redactedKeyNames[V any](m map[string]V) map[string]string {
	names := make(map[string]string, len(m))
	taken := make(map[string]struct{}, len(m))
	for _, k := range cleanKeysFirst(m) {
		key := identKey(k, taken)
		taken[key] = struct{}{}
		names[k] = key
	}
	return names
}

// identKey is a map key as output shows it: as written when cleaning leaves
// it alone, else quoted, so a key that hides characters is shown escaped and
// never reads like another key. The quoted form can be taken too (a key may
// be written that way on purpose), so a numbered suffix is added until the
// key is free. Change paths name keys the same way.
func identKey[V any](k string, out map[string]V) string {
	name := pathKey(k)
	candidate := name
	for i := 2; ; i++ {
		if _, taken := out[candidate]; !taken {
			return candidate
		}
		candidate = name + "#" + strconv.Itoa(i)
	}
}

// payloadFields names the fields whose values are never returned for this
// kind: only their keys are.
func payloadFields(content map[string]any) []string {
	switch kind, _ := content["kind"].(string); ident(kind) {
	case "ConfigMap":
		return []string{"data", "binaryData"}
	case "Secret":
		return []string{"data", "stringData"}
	}
	return nil
}

// redactLine removes credential-shaped substrings and terminal or Unicode
// control characters from a piece of text.
func redactLine(s string) string {
	s = sanitize(s)
	for _, p := range secretLine {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return pemBase64.ReplaceAllStringFunc(s, func(m string) string {
		if base64PrivateKey(m) {
			return redactedValue + m[len(strings.TrimRight(m, "\r\n")):]
		}
		return m
	})
}

// base64PrivateKey reports base64 text, possibly cut short, that decodes to
// a PEM private key.
func base64PrivateKey(m string) bool {
	m = strings.TrimRight(strings.Join(strings.Fields(m), ""), "=")
	m = m[:len(m)-len(m)%4]
	b, err := base64.RawStdEncoding.DecodeString(m)
	if err != nil {
		return false
	}
	head, _, _ := strings.Cut(string(b), "\n")
	return strings.Contains(head, "PRIVATE KEY")
}

// text is redactLine with a length cap, for message-like fields.
func text(s string) string {
	return truncateText(redactLine(s))
}

// truncateText caps s at maxTextLen bytes and marks the cut. The cut backs
// off to the start of a rune, so the result stays valid UTF-8.
func truncateText(s string) string {
	if len(s) <= maxTextLen {
		return s
	}
	n := maxTextLen
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + truncMark
}

// sanitize strips ANSI escapes and the control, bidirectional, zero-width,
// tag, variation selector and invisible filler characters that can hide or
// reorder text in an agent's view.
func sanitize(s string) string {
	if !strings.ContainsFunc(s, isSuspectRune) {
		return s
	}
	s = ansiEscape.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if isSuspectRune(r) {
			return -1
		}
		return r
	}, s)
}

func isSuspectRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t' || r == '\r':
		return false
	case r < 0x20 || r == 0x7f:
		return true
	case r >= 0x80 && r <= 0x9f: // C1 controls, CSI (U+009B) and NEL (U+0085) among them
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069: // bidi controls
		return true
	case r == 0x200B || r == 0x200C || r == 0x200D || r == 0x200E || r == 0x200F || r == 0x2060 || r == 0xFEFF: // zero width
		return true
	case r >= 0xE0000 && r <= 0xE007F: // Unicode tags
		return true
	case r >= 0xFE00 && r <= 0xFE0F, r >= 0xE0100 && r <= 0xE01EF, r >= 0x180B && r <= 0x180F: // variation selectors
		return true
	case r == 0x034F || r == 0x115F || r == 0x1160 || r == 0x3164 || r == 0xFFA0 || r == 0x17B4 || r == 0x17B5: // invisible joiners and fillers
		return true
	case unicode.Is(unicode.Cf, r) && r != 0x00AD:
		return true
	}
	return false
}

// rawToRedactedMap decodes a RawExtension, such as component properties,
// into a map with secret-like values removed. A nil or empty extension
// gives an empty map; undecodable content is returned as a single
// "_raw" entry so nothing is silently dropped.
func rawToRedactedMap(raw *runtime.RawExtension) map[string]any {
	if raw == nil || len(raw.Raw) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(raw.Raw, &m); err != nil {
		return map[string]any{"_raw": text(string(raw.Raw))}
	}
	out, _ := redactMap(m).(map[string]any)
	return out
}
