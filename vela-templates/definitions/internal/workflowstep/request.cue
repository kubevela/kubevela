import (
	"vela/op"
	"vela/http"
	"encoding/json"
)

request: {
	alias: ""
	attributes: {}
	description: "Send request to the url"
	annotations: {
		"category": "External Integration"
	}
	labels: {}
	type: "workflow-step"
}

template: {
	req: http.#HTTPDo & {
		$params: {
			method: parameter.method
			url:    parameter.url
			request: {
				if parameter.body != _|_ {
					body: json.Marshal(parameter.body)
				}
				if parameter.header != _|_ {
					header: parameter.header
				}
				if parameter.timeout != _|_ {
					timeout: parameter.timeout
				}
				if parameter.headersFromSecret != _|_ {
					headersFromSecret: parameter.headersFromSecret
				}
				if parameter.ratelimiter != _|_ {
					ratelimiter: parameter.ratelimiter
				}
			}
		}
	}

	wait: op.#ConditionalWait & {
		continue: req.$returns != _|_
		message:  "Waiting for response from \(parameter.url)"
	}

	fail: op.#Steps & {
		if req.$returns.statusCode >= 400 {
			requestFail: op.#Fail & {
				message: "request of \(parameter.url) is fail: \(req.$returns.statusCode)"
			}
		}
	}

	// The body is kept as sent; response holds it parsed, only when it is JSON, so an empty
	// or text reply succeeds rather than failing the step after the request has been made.
	if req.$returns != _|_ {
		responseBody: req.$returns.body
		if json.Valid(req.$returns.body) {
			response: json.Unmarshal(req.$returns.body)
		}
	}

	parameter: {
		url:    string
		method: *"GET" | "POST" | "PUT" | "DELETE"
		body?: {...}
		header?: [string]: string
		// +usage=The timeout of this request (Go duration string, e.g. "30s", "2m", "500ms"). Defaults to 3s when omitted; must be greater than 0 and at most the controller's maximum, 60s by default. Invalid values fail when the step runs.
		// +ui:advanced
		timeout?: string & =~"^(([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+$"
		// +usage=Headers whose values are sourced from Kubernetes Secrets in the Application's namespace
		headersFromSecret?: [...{
			// +usage=The HTTP header name to set
			header: string
			// +usage=The name of the Kubernetes Secret
			secret: string
			// +usage=The key within Secret.Data whose value becomes the header value
			key: string
		}]
		// +usage=The rate limiter of the request
		// +ui:advanced
		ratelimiter?: {
			// +usage=The maximum number of requests allowed within the period. Must be greater than 0.
			limit: int & >0
			// +usage=The time window for rate limiting (Go duration string, e.g. "1s", "100ms"). 
			period: string & =~"^(0|(([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+)$"
		}
	}
}
