package server

import (
	"context"
	"log/slog"
)

// markRelayAccepted records when a relay's subscription was accepted (#3059).
// 書けなくても承認は止めない (観測のための記録)。
func (s *Server) markRelayAccepted(id string) {
	if err := s.relayHealthStore.MarkAccepted(context.Background(), id); err != nil {
		slog.Warn("relay health: could not record the acceptance", "relayId", id, "err", err)
	}
}
