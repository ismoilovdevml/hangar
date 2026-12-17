package replication

import "context"

// RunScheduled is one pass of the scheduled task, for tests.
func (s *Service) RunScheduled(ctx context.Context) error {
	_, _, err := s.scheduled(ctx, func(string, ...any) {})
	return err
}
