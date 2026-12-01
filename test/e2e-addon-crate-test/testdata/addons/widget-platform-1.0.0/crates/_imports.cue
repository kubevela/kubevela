// External crate imports (pkg/addon/crate_import.go).
//
// Rules:
//   - literal CUE only: no parameter.* or context.* references
//   - `crate` is required; `enabled` defaults to true
//   - `registry` names a vela crate registry (empty means the sole registry,
//     or the one called "catalog"); an oci or git address is refused
//   - `version` is an exact version or a semver range, which installs the
//     highest matching tag; empty means the highest semver tag
//   - `modules: {<line>: {name, version, registry}}` in place of `registry`
//     and `version` installs each definition module as that line of the crate
//   - which lines install is narrowed in metadata.cue, not here
// Each enabled crate entry becomes a `type: crate` component, named
// crate-<crate> on a first install (an upgrade keeps the name the installed
// addon gave it), depending on the addon's resource and outputs components;
// an entry of modules renders as an inline crate does.
imports: [{
	crate:    "widget-kit"
	registry: "e2e-crates"
	version:  "1.0.0"
}]
