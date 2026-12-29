package mcpserver

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/apikey"
)

var _ = Describe("effectiveScope", Label("unit", "mcp"), func() {
	DescribeTable(
		"writes only when the server, the user and the connection all allow it",
		func(
			server, user bool, granted, scope apikey.Scope, block WriteBlock,
		) {
			got, why := effectiveScope(granted, server, user)
			Expect(got).To(Equal(scope))
			Expect(why).To(Equal(block))
		},
		Entry("all three", true, true, apikey.ScopeFull,
			apikey.ScopeFull, WriteBlock("")),
		Entry("read connection", true, true, apikey.ScopeRead,
			apikey.ScopeRead, WriteBlock("connection")),
		Entry("user off", true, false, apikey.ScopeFull,
			apikey.ScopeRead, WriteBlock("user")),
		Entry("user off, read connection", true, false, apikey.ScopeRead,
			apikey.ScopeRead, WriteBlock("user")),
		Entry("server off", false, true, apikey.ScopeFull,
			apikey.ScopeRead, WriteBlock("server")),
		Entry("server off, read connection", false, true, apikey.ScopeRead,
			apikey.ScopeRead, WriteBlock("server")),
		Entry("server and user off", false, false, apikey.ScopeFull,
			apikey.ScopeRead, WriteBlock("server")),
		Entry("nothing allows it", false, false, apikey.ScopeRead,
			apikey.ScopeRead, WriteBlock("server")),
		Entry("a scope nobody knows", true, true, apikey.Scope("other"),
			apikey.ScopeRead, WriteBlock("connection")),
	)
})
