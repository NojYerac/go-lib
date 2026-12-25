package http

import "time"

// ReadHeaderTimeout returns the header timeout of a server from NewServer.
func ReadHeaderTimeout(s Server) time.Duration {
	return s.(*server).readHeaderTimeout
}
