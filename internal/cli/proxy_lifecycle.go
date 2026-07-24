package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	webSocketRelayReadHeaderTimeout = 5 * time.Second
	webSocketRelayHTTPIdleTimeout   = 30 * time.Second
	webSocketRelayShutdownTimeout   = 10 * time.Second
	webSocketRelayMaxHeaderBytes    = 16 << 10
)

type proxyLifecycle interface {
	Serve(net.Listener) error
	Shutdown()
}

type proxyProcess struct {
	proxy               proxyLifecycle
	legacyListener      net.Listener
	webSocketListener   net.Listener
	webSocketHTTPServer *http.Server
	shutdownTimeout     time.Duration
}

func newWebSocketRelayHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: webSocketRelayReadHeaderTimeout,
		IdleTimeout:       webSocketRelayHTTPIdleTimeout,
		MaxHeaderBytes:    webSocketRelayMaxHeaderBytes,
	}
}

func (p *proxyProcess) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Each listener reports why it stopped before waking the shutdown path.
	serveErrors := make(chan error, 2)
	var serving sync.WaitGroup

	serving.Go(func() {
		err := p.proxy.Serve(p.legacyListener)
		if err != nil {
			err = fmt.Errorf("legacy proxy listener stopped: %w", err)
		}
		serveErrors <- err
		cancel()
	})

	if p.webSocketHTTPServer != nil {
		serving.Go(func() {
			serveErrors <- fmt.Errorf(
				"websocket relay listener stopped: %w",
				p.webSocketHTTPServer.Serve(p.webSocketListener),
			)
			cancel()
		})
	}

	var shutdownErr error
	err := waitAndShutdown(ctx, serveErrors, func() {
		p.legacyListener.Close() //nolint: errcheck

		if p.webSocketHTTPServer != nil {
			shutdownTimeout := p.shutdownTimeout
			if shutdownTimeout <= 0 {
				shutdownTimeout = webSocketRelayShutdownTimeout
			}

			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()

			if err := p.webSocketHTTPServer.Shutdown(shutdownCtx); err != nil {
				shutdownErr = fmt.Errorf("cannot shut down websocket relay listener: %w", err)
			}
		}

		p.proxy.Shutdown()
		serving.Wait()
	})
	if err != nil {
		return err
	}

	return shutdownErr
}
