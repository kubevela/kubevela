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

package credential

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// awsSchema is the schema.json of the aws provider registration.
const awsSchema = `{"type":"object","additionalProperties":false,
 "required":["clusterName","region","roleArn","externalId"],
 "properties":{
   "clusterName":{"type":"string","minLength":1},
   "region":{"type":"string","minLength":1},
   "roleArn":{"type":"string","pattern":"^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$"},
   "externalId":{"type":"string","minLength":1},
   "accountRoleArn":{"type":"string","pattern":"^arn:aws[a-z-]*:iam::[0-9]{12}:role/.+$"},
   "identity":{"type":"string","enum":["podIdentity","irsa"]}},
 "x-kubernetes-validations":[]}`

const celSchema = `{"type":"object",
 "properties":{"region":{"type":"string"}},
 "x-kubernetes-validations":[{"rule":"self.region != 'us-gov-west-1'","message":"region not allowed"}]}`

const validAWSConfig = `{"clusterName":"c1","region":"us-east-1","roleArn":"arn:aws:iam::123456789012:role/r","externalId":"x"}`

var _ = Describe("CheckProviderConfig", func() {
	check := func(schema, config string) (error, error) {
		return CheckProviderConfig([]byte(schema), []byte(config))
	}

	It("accepts a config with the four required keys", func() {
		schemaErr, configErr := check(awsSchema, validAWSConfig)
		Expect(schemaErr).NotTo(HaveOccurred())
		Expect(configErr).NotTo(HaveOccurred())
	})

	It("names the missing required key", func() {
		_, configErr := check(awsSchema, `{"clusterName":"c1","roleArn":"arn:aws:iam::123456789012:role/r","externalId":"x"}`)
		Expect(configErr).To(MatchError(ContainSubstring("config.region")))
	})

	DescribeTable("rejects a config that does not fit",
		func(config, want string) {
			schemaErr, configErr := check(awsSchema, config)
			Expect(schemaErr).NotTo(HaveOccurred())
			Expect(configErr).To(MatchError(ContainSubstring(want)))
		},
		Entry("roleArn not an ARN", `{"clusterName":"c1","region":"us-east-1","roleArn":"not-an-arn","externalId":"x"}`, "config.roleArn"),
		Entry("unknown key", `{"clusterName":"c1","region":"us-east-1","roleArn":"arn:aws:iam::123456789012:role/r","externalId":"x","foo":"bar"}`, "foo"),
		Entry("identity outside the enum", `{"clusterName":"c1","region":"us-east-1","roleArn":"arn:aws:iam::123456789012:role/r","externalId":"x","identity":"other"}`, "config.identity"),
		Entry("empty externalId", `{"clusterName":"c1","region":"us-east-1","roleArn":"arn:aws:iam::123456789012:role/r","externalId":""}`, "config.externalId"),
		Entry("wrong type", `{"clusterName":7,"region":"us-east-1","roleArn":"arn:aws:iam::123456789012:role/r","externalId":"x"}`, "config.clusterName"),
		Entry("empty bytes", ``, "parse config"),
		Entry("not JSON", `not json`, "parse config"),
		Entry("a JSON array", `[1,2]`, "must be a JSON object"),
		Entry("JSON null", `null`, "must be a JSON object"),
	)

	It("leaves the rejected value out of the message", func() {
		_, configErr := check(awsSchema, `{"clusterName":"c1","region":"us-east-1","roleArn":"arn:aws:iam::1:role/do-not-echo","externalId":"x","identity":"do-not-echo-either"}`)
		Expect(configErr).To(HaveOccurred())
		Expect(configErr.Error()).NotTo(ContainSubstring("do-not-echo"))
	})

	DescribeTable("names the field and the error type, never the value",
		func(schema, config string) {
			schemaErr, configErr := check(schema, config)
			Expect(schemaErr).NotTo(HaveOccurred())
			Expect(configErr).To(MatchError(ContainSubstring("config.a")))
			Expect(configErr.Error()).NotTo(ContainSubstring("secret-thing"))
		},
		Entry("format error", `{"type":"object","properties":{"a":{"type":"string","format":"uuid"}}}`, `{"a":"secret-thing"}`),
		Entry("messageExpression", `{"type":"object","properties":{"a":{"type":"string",
		  "x-kubernetes-validations":[{"rule":"self == 'ok'","messageExpression":"'bad value ' + self"}]}}}`, `{"a":"secret-thing"}`),
		Entry("pattern", `{"type":"object","properties":{"a":{"type":"string","pattern":"^ok$"}}}`, `{"a":"secret-thing"}`),
	)

	It("gives the same message for the same config", func() {
		config := `{"clusterName":"","region":"","roleArn":"x","externalId":""}`
		_, first := check(awsSchema, config)
		for range 5 {
			_, again := check(awsSchema, config)
			Expect(again).To(Equal(first))
		}
	})

	Context("with a CEL rule", func() {
		It("rejects the forbidden region with the rule message", func() {
			_, configErr := check(celSchema, `{"region":"us-gov-west-1"}`)
			Expect(configErr).To(MatchError(ContainSubstring("region not allowed")))
		})

		It("accepts another region", func() {
			schemaErr, configErr := check(celSchema, `{"region":"us-east-1"}`)
			Expect(schemaErr).NotTo(HaveOccurred())
			Expect(configErr).NotTo(HaveOccurred())
		})

		It("rejects a non-object without panicking", func() {
			_, configErr := check(celSchema, `[1,2]`)
			Expect(configErr).To(HaveOccurred())
		})
	})

	DescribeTable("reports a schema it cannot use as a schema error",
		func(schema, want string) {
			schemaErr, configErr := check(schema, `{"region":"us-east-1"}`)
			Expect(schemaErr).To(MatchError(ContainSubstring(want)))
			Expect(configErr).NotTo(HaveOccurred())
		},
		Entry("empty", ``, "parse schema"),
		Entry("not JSON", `not json`, "parse schema"),
		Entry("root type is not object", `{"type":"string"}`, "root type must be object"),
		Entry("CEL rule does not compile", `{"type":"object","properties":{"region":{"type":"string"}},"x-kubernetes-validations":[{"rule":"self.("}]}`, "CEL rule 0"),
		Entry("nested CEL rule does not compile", `{"type":"object","properties":{"region":{"type":"string","x-kubernetes-validations":[{"rule":"self.("}]}}}`, "schema.properties.region.x-kubernetes-validations: CEL rule 0"),
		Entry("root CEL rule uses a resource-root field", `{"type":"object","properties":{"region":{"type":"string"}},"x-kubernetes-validations":[{"rule":"!has(self.kind)"}]}`, "CEL rule 0"),
		Entry("CEL rule inside allOf", `{"type":"object","properties":{"region":{"type":"string"}},"allOf":[{"x-kubernetes-validations":[{"rule":"false","message":"never"}]}]}`, "under allOf"),
		Entry("CEL rule inside anyOf", `{"type":"object","properties":{"region":{"type":"string"}},"anyOf":[{"x-kubernetes-validations":[{"rule":"false"}]}]}`, "under allOf"),
		Entry("CEL rule inside oneOf", `{"type":"object","properties":{"region":{"type":"string"}},"oneOf":[{"x-kubernetes-validations":[{"rule":"false"}]}]}`, "under allOf"),
		Entry("CEL rule inside not", `{"type":"object","properties":{"region":{"type":"string"}},"not":{"x-kubernetes-validations":[{"rule":"false"}]}}`, "under allOf"),
		Entry("CEL rule nested under allOf properties", `{"type":"object","properties":{"region":{"type":"string"}},"allOf":[{"properties":{"region":{"x-kubernetes-validations":[{"rule":"false"}]}}}]}`, "under allOf"),
		Entry("CEL rule inside allOf of a property", `{"type":"object","properties":{"region":{"type":"string","allOf":[{"x-kubernetes-validations":[{"rule":"false"}]}]}}}`, "under allOf"),
		Entry("misspelt x-kubernetes-validation at the root",
			`{"type":"object","x-kubernetes-validation":[{"rule":"false"}]}`, `"x-kubernetes-validation"`),
		Entry("misspelt x-kubernetes-validation inside a property",
			`{"type":"object","properties":{"region":{"type":"string","x-kubernetes-validation":[{"rule":"false"}]}}}`, `"x-kubernetes-validation"`),
		// JSONSchemaProps has no const field, so const is an unknown keyword.
		Entry("const", `{"type":"object","properties":{"region":{"type":"string","const":"us-east-1"}}}`, `"const"`),
		Entry("unknown keyword under items", `{"type":"object","properties":{"l":{"type":"array","items":{"type":"string","bogus":1}}}}`, `"bogus"`),
		Entry("unknown keyword under an items array", `{"type":"object","properties":{"l":{"type":"array","items":[{"type":"string","bogus":1}]}}}`, `"bogus"`),
		Entry("unknown keyword under additionalProperties", `{"type":"object","additionalProperties":{"type":"string","bogus":1}}`, `"bogus"`),
		Entry("unknown keyword under allOf", `{"type":"object","allOf":[{"bogus":1}]}`, `"bogus"`),
		Entry("unknown keyword under not", `{"type":"object","not":{"bogus":1}}`, `"bogus"`),
		Entry("unknown keyword under patternProperties", `{"type":"object","patternProperties":{"^a":{"bogus":1}}}`, `"bogus"`),
		Entry("unknown keyword under definitions", `{"type":"object","definitions":{"a":{"bogus":1}}}`, `"bogus"`),
		Entry("unknown keyword under dependencies", `{"type":"object","dependencies":{"a":{"bogus":1}}}`, `"bogus"`),
		Entry("a rule using oldSelf",
			`{"type":"object","properties":{"region":{"type":"string","x-kubernetes-validations":[{"rule":"self == oldSelf"}]}}}`, "oldSelf"),
		Entry("a messageExpression using oldSelf",
			`{"type":"object","properties":{"region":{"type":"string"}},"x-kubernetes-validations":[{"rule":"self.region != 'x'","messageExpression":"'was ' + string(oldSelf.region)"}]}`, "oldSelf"),
	)

	It("compiles a schema that uses every structural keyword", func() {
		schemaErr, _ := check(`{"type":"object","properties":{
		  "l":{"type":"array","items":{"type":"string"}},
		  "m":{"type":"object","additionalProperties":{"type":"string"}},
		  "b":{"type":"object","additionalProperties":false},
		  "d":{"type":"string","default":"x","enum":["x","y"],"example":"x","x-kubernetes-validations":[{"rule":"self != 'z'","messageExpression":"'bad ' + self"}]}}}`, `{}`)
		Expect(schemaErr).NotTo(HaveOccurred())
	})
})
