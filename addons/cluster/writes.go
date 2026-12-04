package cluster

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/valyala/fasthttp"
)

// readOnlyPrefixes are /api routes whose non-GET methods change no configuration: they search,
// preview, test or authenticate. A write there triggers nothing on peers.
var readOnlyPrefixes = []string{
	"/api/session/",
	"/api/logs",
	"/api/mcp-logs",
	"/api/relay-logs",
	"/api/agent-logs",
	"/api/dev/",
	"/api/ws",
}

// isConfigWrite reports whether a finished request changed configuration that peers must apply.
func isConfigWrite(method, path string, status int) bool {
	if method == fasthttp.MethodGet || method == fasthttp.MethodHead || method == fasthttp.MethodOptions {
		return false
	}
	if status < 200 || status >= 300 || !strings.HasPrefix(path, "/api/") {
		return false
	}
	for _, p := range readOnlyPrefixes {
		if strings.HasPrefix(path, p) {
			return false
		}
	}
	return true
}

// WriteObserver tells peers about every successful configuration write this node serves. It
// runs in front of the router, so it sees every management handler, including ones added
// upstream later. Publishing happens off the request path through a bounded queue; when the
// queue is full the event is dropped and the periodic reconcile catches up.
type WriteObserver struct {
	bus      *Bus
	events   chan configEvent
	requests atomic.Uint64 // every request this node served, for the node's request rate
}

// NewWriteObserver starts the publisher goroutine; it stops when ctx ends.
func NewWriteObserver(ctx context.Context, bus *Bus) *WriteObserver {
	w := &WriteObserver{bus: bus, events: make(chan configEvent, 256)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-w.events:
				w.bus.Publish(ctx, envelope{Config: &e})
			}
		}
	}()
	return w
}

// Wrap returns next followed by the write notification.
func (w *WriteObserver) Wrap(next fasthttp.RequestHandler) fasthttp.RequestHandler {
	return func(ctx *fasthttp.RequestCtx) {
		w.requests.Add(1)
		next(ctx)
		method, path := string(ctx.Method()), string(ctx.Request.URI().PathOriginal())
		if !isConfigWrite(method, path, ctx.Response.StatusCode()) {
			return
		}
		select {
		case w.events <- configEvent{Method: method, Path: path}:
		default:
		}
	}
}
