// The deDupVolumesArray every built-in workload template carried before the keyed rewrite: it compared
// each volume with every earlier one. Kept to prove the linear rewrite renders the same volumes.
deDupVolumesArray: [
	for val in [
		for i, vi in volumesList {
			for j, vj in volumesList if j < i && vi.name == vj.name {
				_ignore: true
			}
			vi
		},
	] if val._ignore == _|_ {
		val
	},
]
