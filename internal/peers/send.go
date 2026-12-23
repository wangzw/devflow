package peers

import (
	"context"
	"errors"
	"fmt"
)

// Send delivers text once to address without retrying.
func (s *service) Send(ctx context.Context, address, text string) error {
	gw, _, err := s.readyForGatewayCall(ctx)
	if err != nil {
		return err
	}
	return mapSendServiceError(gw.Send(ctx, address, text))
}

func mapSendServiceError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrNotFound):
		return ErrNotFound
	case errors.Is(err, ErrNotVisible):
		return ErrNotVisible
	case errors.Is(err, ErrInboxUnwritable):
		return ErrInboxUnwritable
	case errors.Is(err, ErrNotRegistered):
		return ErrNotRegistered
	case isContextError(err):
		return err
	default:
		return fmt.Errorf("peers: send message: %w", err)
	}
}
