package config

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("key_value_list validator", func() {
	DescribeTable("accepts well-formed lists",
		func(s string) { Expect(isKeyValueList(s)).To(BeTrue()) },
		Entry("single pair", "a=b"),
		Entry("several pairs", "a=b,c=d"),
		Entry("value containing '='", "authorization=Bearer abc=="),
		Entry("surrounding spaces", " a = b , c=d "),
	)
	DescribeTable("rejects malformed lists",
		func(s string) { Expect(isKeyValueList(s)).To(BeFalse()) },
		Entry("no separator", "novalue"),
		Entry("empty key", "=v"),
		Entry("empty value", "k="),
		Entry("empty pair", "a=b,,c=d"),
		Entry("trailing comma", "a=b,"),
	)
})
