import "vela/http"

methods: {
	type:        "source"
	description: "Reads a version and posts a report, through vela/http's derived definitions"
}
template: {
	schema: {version: string, report: string}
	consumableFrom: ["component"]
	_version: http.#Get & {$params: url: "https://example.com/version"}
	_report: http.#Post & {$params: {url: "https://example.com/report", request: body: "hi"}}
	output: {
		version: _version.$returns.body
		report:  _report.$returns.body
	}
	parameter: {}
}
