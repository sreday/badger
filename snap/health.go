package snap

import (
	"context"

	"github.com/sreday/badger/web"
)

// Healthy is asked by the server's /healthz: can Snap's main lock be taken?
// A lock that stays held means its pages hang (as on 2026-11-27).
func (s *Server) Healthy(ctx context.Context) error { return web.LockFree(ctx, &s.mu, &s.store.mu) }
