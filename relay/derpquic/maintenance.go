package derpquic

// SetMaintenance closes every connection and admits none while it is on. Unlike a drain it is taken back: the relay then
// admits again with the authority it holds. Clients get the non-fatal ErrDraining and keep asking.
func (s *Server) SetMaintenance(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maintenance == on {
		return
	}
	s.maintenance = on
	if !on {
		return
	}
	for _, p := range s.registeredConnsLocked() {
		s.unregisterLocked(p) // the deferred cleanup of the carrier no longer finds the entry
		p.end(ErrDraining.Code, ErrDraining.Message)
	}
}

func (s *Server) InMaintenance() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maintenance
}
