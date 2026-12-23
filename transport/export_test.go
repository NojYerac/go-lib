package transport

// ServerConfig returns the configuration that a server from NewServer reads.
func ServerConfig(s Server) Configuration {
	return s.(*server).config
}
