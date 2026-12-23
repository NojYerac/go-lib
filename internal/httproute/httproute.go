// Package httproute holds the rule for which HTTP policy keys belong to a
// net/http.ServeMux route. The authz coverage check and the transport/http auth
// middleware share it, so that they cannot disagree.
package httproute

import (
	"maps"
	"net/url"
	"slices"
	"strings"
)

// Key is a parsed HTTP policy key, "METHOD /path".
type Key struct {
	// Operation is the key as written in the policy map.
	Operation string
	method    string
	segments  []string
}

// ParseKeys returns the HTTP keys of a policy map, sorted by operation. A key
// without a method, such as a gRPC method name, is not an HTTP key.
func ParseKeys[V any](policies map[string]V) []Key {
	var keys []Key
	for _, operation := range slices.Sorted(maps.Keys(policies)) {
		method, path, ok := strings.Cut(strings.TrimSpace(operation), " ")
		if !ok {
			continue
		}
		path = "/" + strings.TrimPrefix(strings.TrimSpace(path), "/")
		keys = append(keys, Key{Operation: operation, method: method, segments: strings.Split(path, "/")})
	}
	return keys
}

// HasMethod reports whether the key is for method.
func (k Key) HasMethod(method string) bool {
	return strings.EqualFold(k.method, method)
}

// MatchesPath reports whether the key names exactly the requested path, as
// returned by PathSegments. A key with a wildcard never does, even if the request
// spells the wildcard out.
func (k Key) MatchesPath(requestPath []string) bool {
	return slices.Equal(k.segments, requestPath) &&
		!slices.ContainsFunc(k.segments, func(s string) bool { return keyKind(s) != literalSegment })
}

// MatchesPattern reports whether the key has the shape of a route's path, as
// returned by PatternSegments: literals equal literals, and a wildcard stands for
// the same kind of wildcard.
func (k Key) MatchesPattern(pattern []string) bool {
	return slices.EqualFunc(k.segments, pattern, func(key, segment string) bool {
		kind := keyKind(key)
		if kind != patternKind(segment) {
			return false
		}
		return kind != literalSegment || key == unescapeSegment(segment)
	})
}

// PatternSegments splits the path of a ServeMux pattern, without its method or
// host. It returns nil if the pattern has no path.
func PatternSegments(pattern string) []string {
	start := strings.Index(pattern, "/")
	if start < 0 {
		return nil
	}
	return strings.Split(pattern[start:], "/")
}

// PathSegments splits an escaped path the way ServeMux does, before decoding, so
// that an encoded "/" stays inside its segment.
func PathSegments(escapedPath string) []string {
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

// keyKind also reads the ":name" and "*" wildcards that a policy key may use.
func keyKind(segment string) segmentKind {
	if segment == "*" || len(segment) > 1 && strings.HasPrefix(segment, ":") {
		return wildcardSegment
	}
	return patternKind(segment)
}
