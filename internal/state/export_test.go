package state

func (s *Store) TakeReserveAway() bool { return s.freeReserve() }
