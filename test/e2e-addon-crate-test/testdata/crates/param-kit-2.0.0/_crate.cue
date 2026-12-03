// param-kit takes parameters, which the addon importing it passes from
// metadata.cue. 2.0.0 drops the v2 line.
crate:   "param-kit"
version: "2.0.0"
parameter: {
	tier:  *"standard" | "premium"
	tags?: [string]: string
}
