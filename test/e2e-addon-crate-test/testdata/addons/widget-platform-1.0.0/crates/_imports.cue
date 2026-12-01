// External crate imports (pkg/addon/crate_import.go).
//
// Rules on this branch:
//   - literal CUE only: no parameter.* or context.* references
//   - `crate` is required; `enabled` defaults to true
//   - exactly ONE entry in `sources`, unless every source names an apiLine
//   - a crate source reads only `registry` (a vela crate registry name; empty
//     means the sole registry or the one called "catalog") and `version` (an
//     exact version or a semver range, which installs the highest matching
//     tag; empty means the highest semver tag). `versions` is
//     accepted but only logged; an oci or git address is refused.
//   - a source with `apiLine` names a definition module (`name`, a
//     `version` or range, `registry`) that installs as that line of the crate.
// Each enabled crate entry becomes a `type: crate` component named after the
// crate, depending on the addon's resource and outputs components; an entry
// of module lines renders as an inline crate does.
imports: [{
	crate: "widget-kit"
	sources: [{
		registry: "e2e-crates"
		version:  "1.0.0"
	}]
}]
