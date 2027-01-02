package regional

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// ServeTLS owns a prepared internal listener. Closing sockets bounds network
// shutdown, but does not join handlers that still own a transaction or stream.
func ServeTLS(ctx context.Context, server *http.Server, listener net.Listener, grace time.Duration, onFailure func()) error {
	run, cancel := context.WithCancel(ctx)
	server.BaseContext = func(net.Listener) context.Context { return run }
	var active sync.RWMutex
	handler := server.Handler
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.RLock()
		defer active.RUnlock()
		if run.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	})

	done := make(chan error, 1)
	context.AfterFunc(run, func() {
		shutdown, stop := context.WithTimeout(context.Background(), grace)
		err := server.Shutdown(shutdown)
		stop()
		if err != nil {
			err = errors.Join(err, server.Close())
		}
		done <- err
	})
	err := server.Serve(tls.NewListener(listener, server.TLSConfig))
	if ctx.Err() == nil && onFailure != nil {
		// Fence new admissions immediately, even if an old handler takes
		// longer than the network grace period to finish its transaction.
		onFailure()
	} else if errors.Is(err, http.ErrServerClosed) && ctx.Err() != nil {
		err = nil
	}
	cancel() // a listener error must also stop already accepted requests
	shutdownErr := <-done
	// No handler can pass the cancellation check after this barrier.
	active.Lock()
	active.Unlock()
	return errors.Join(err, shutdownErr)
}
