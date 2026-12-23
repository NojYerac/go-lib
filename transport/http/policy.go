package http

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nojyerac/go-lib/authz"
)

// routedRequirement returns the policy entry written for the route the mux chose
// for r. PolicyMap.Requirement matches by path alone, so it can give a route with
// no policy the entry, Public() included, of another route.
//
// An entry is for the route if its method is the request's and its path is either
// the request's exact path or the route's pattern: literals equal literals, and a
// wildcard stands for the same kind of wildcard. An exact path wins. Between
// spellings of one route, a role requirement wins over Public().
func routedRequirement(policies authz.PolicyMap, r *http.Request) (authz.Requirement, bool) {
	requestPath := pathSegments(r.URL.EscapedPath())
	var pattern []string
	if start := strings.Index(r.Pattern, "/"); start >= 0 {
		pattern = strings.Split(r.Pattern[start:], "/")
	}

	var exact, shaped match
	for _, operation := range slices.Sorted(maps.Keys(policies)) {
		method, path, ok := strings.Cut(strings.TrimSpace(operation), " ")
		if !ok || !strings.EqualFold(method, r.Method) {
			continue
		}
		key := strings.Split("/"+strings.TrimPrefix(strings.TrimSpace(path), "/"), "/")
		switch {
		case isExactPath(key, requestPath):
			exact.offer(policies[operation])
		case isPattern(key, pattern):
			shaped.offer(policies[operation])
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

// pathSegments splits an escaped path the way ServeMux does, before decoding, so
// that an encoded "/" stays inside its segment.
func pathSegments(escapedPath string) []string {
	segments := strings.Split(escapedPath, "/")
	for i, segment := range segments {
		segments[i] = unescapeSegment(segment)
	}
	return segments
}

func unescapeSegment(segment string) string {
	decoded, err := url.PathUnescape(segment)
	if err != nil {
		return segment
	}
	return decoded
}

// isExactPath reports whether key names exactly the requested path. A key with a
// wildcard never does, even if the request spells the wildcard out.
func isExactPath(key, requestPath []string) bool {
	return slices.Equal(key, requestPath) &&
		!slices.ContainsFunc(key, func(s string) bool { return keyKind(s) != literalSegment })
}

// isPattern reports whether key has the shape of a ServeMux pattern's path.
func isPattern(key, pattern []string) bool {
	return slices.EqualFunc(key, pattern, func(k, p string) bool {
		kind := keyKind(k)
		if kind != patternKind(p) {
			return false
		}
		return kind != literalSegment || k == unescapeSegment(p)
	})
}

type segmentKind int

// The kinds are a literal, {name}, {name...} and {$}.
const (
	literalSegment segmentKind = iota
	wildcardSegment
	restSegment
	endSegment
)

func patternKind(segment string) segmentKind {
	switch {
	case !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}"):
		return literalSegment
	case segment == "{$}":
		return endSegment
	case strings.HasSuffix(segment, "...}"):
		return restSegment
	default:
		return wildcardSegment
	}
}

// keyKind also reads the ":name" and "*" wildcards that PolicyMap accepts.
func keyKind(segment string) segmentKind {
	if segment == "*" || len(segment) > 1 && strings.HasPrefix(segment, ":") {
		return wildcardSegment
	}
	return patternKind(segment)
}
