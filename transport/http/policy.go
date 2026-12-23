package http

import (
	"net/http"

	"github.com/nojyerac/go-lib/authz"
	"github.com/nojyerac/go-lib/internal/httproute"
)

// routedRequirement returns the policy entry written for the route the mux chose
// for r. PolicyMap.Requirement matches by path alone, so it can give a route with
// no policy the entry, Public() included, of another route.
//
// An entry is for the route if its method is the request's and its path is either
// the request's exact path or the route's pattern. An exact path wins. Between
// spellings of one route, a role requirement wins over Public().
//
// keys are the parsed keys of policies. A key that has since been deleted from
// policies no longer applies.
func routedRequirement(policies authz.PolicyMap, keys []httproute.Key, r *http.Request) (authz.Requirement, bool) {
	requestPath := httproute.PathSegments(r.URL.EscapedPath())
	pattern := httproute.PatternSegments(r.Pattern)

	var exact, shaped match
	for _, key := range keys {
		requirement, ok := policies[key.Operation]
		if !ok || !key.HasMethod(r.Method) {
			continue
		}
		switch {
		case key.MatchesPath(requestPath):
			exact.offer(requirement)
		case key.MatchesPattern(pattern):
			shaped.offer(requirement)
		}
	}
	if exact.found {
		return exact.requirement, true
	}
	return shaped.requirement, shaped.found
}

type match struct {
	requirement authz.Requirement
	found       bool
}

func (m *match) offer(requirement authz.Requirement) {
	if !m.found || m.requirement.IsPublic() {
		m.requirement, m.found = requirement, true
	}
}
