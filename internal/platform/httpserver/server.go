// Package httpserver runs an http.Server with graceful shutdown.
package httpserver

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Run starts srv and blocks until it stops. When ctx is cancelled the server
// is shut down gracefully: no new connections are accepted and in-flight
// requests get up to shutdownTimeout to finish, after which connections are
// closed forcibly.
//
// Run returns nil after a clean shutdown and a classified error otherwise.
func Run(ctx context.Context, srv *http.Server, shutdownTimeout time.Duration) error {
	errCh := make(chan error, 1)
	go func() {
		err := srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return apperr.Wrap(apperr.KindUnavailable, "http_listen_failed", "http server failed", err)
		}
		return nil
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
		return apperr.Wrap(apperr.KindTimeout, "http_shutdown_failed", "http server did not shut down cleanly", err)
	}
	return <-errCh
}
